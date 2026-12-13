package snx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
)

func (s *Service) Git() http.Handler { return http.HandlerFunc(s.serveGit) }

func (s *Service) serveGit(w http.ResponseWriter, r *http.Request) {
	repo, route, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/git/"), "/")
	id, ext := strings.CutSuffix(repo, ".git")
	const query = "service=git-receive-pack"
	discovery := r.Method == http.MethodGet && route == "info/refs" && r.URL.RawQuery == query
	post := r.Method == http.MethodPost && route == "git-receive-pack" && r.URL.RawQuery == ""
	if !ok || !ext || !strings.HasPrefix(r.URL.Path, "/git/") || !(discovery || post) {
		http.NotFound(w, r)
		return
	}
	// Serialize launch with stop/start. The operation token covers the whole
	// POST and passes unchanged to the background workspace worker.
	unlock := s.lockPorts(id)
	b, err := s.Inspect(r.Context(), id)
	if err != nil || b.GitURL == "" || b.State != Running || s.expired(b) {
		unlock()
		http.NotFound(w, r)
		return
	}
	env := map[string]string{
		"REQUEST_METHOD": r.Method, "GIT_HTTP_EXPORT_ALL": "1",
		"GIT_PROJECT_ROOT": "/var/lib/snx",
		"PATH_INFO":        "/repo.git/info/refs", "QUERY_STRING": query,
	}
	p := Process{Dir: "/", Argv: []string{"git", "http-backend"}, Env: env, Stderr: io.Discard}
	var owner string
	var release func()
	if post {
		owner, release, err = s.claim(r.Context(), id, "receive")
		if err != nil {
			unlock()
			http.Error(w, "sandbox busy", http.StatusConflict)
			return
		}
		// HTTP/1.1 Git sends a probe before a large, chunked push. The CGI
		// backend may emit headers while still consuming the request body.
		_ = http.NewResponseController(w).EnableFullDuplex()
		env["PATH_INFO"], env["QUERY_STRING"] = "/repo.git/git-receive-pack", ""
		env["CONTENT_TYPE"] = r.Header.Get("Content-Type")
		if r.ContentLength >= 0 {
			env["CONTENT_LENGTH"] = strconv.FormatInt(r.ContentLength, 10)
		}
		p.Stdin = r.Body
		p.Argv = []string{"flock", "/var/lib/snx/repo.git", "git", "http-backend"}
	}
	out, pipe := io.Pipe()
	p.Stdout = pipe
	go func() {
		h, err := s.host.Run(s.daemon, id, p)
		unlock()
		if err == nil {
			var code int
			code, err = h.Wait()
			if err == nil && code != 0 {
				err = fmt.Errorf("git http-backend exit %d", code)
			}
		}
		pipe.CloseWithError(err)
	}()
	if err := relayGit(w, out); err != nil {
		// Wait for the backend even if the client disconnected. The ref may
		// have been updated before the last response packet was written.
		_, _ = io.Copy(io.Discard, out)
		slog.Warn("git response", "id", id, "error", err)
	}
	if post {
		if err := s.deliver(s.daemon, id, owner, release, false); err != nil {
			slog.Error("git delivery", "id", id, "error", err)
		}
	}
}

func relayGit(w http.ResponseWriter, out io.Reader) error {
	br := bufio.NewReader(out)
	headers, err := textproto.NewReader(br).ReadMIMEHeader()
	status := http.StatusOK
	if raw := headers.Get("Status"); err == nil && raw != "" {
		code, _, _ := strings.Cut(raw, " ")
		status, err = strconv.Atoi(code)
		headers.Del("Status")
	}
	if err != nil || status < 200 || status > 599 || len(headers) == 0 {
		http.Error(w, "invalid Git response", http.StatusBadGateway)
		return errors.New("invalid Git response")
	}
	for name, values := range headers {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(status)
	_, err = io.Copy(w, br)
	return err
}

// The lock is also held by an orphaned receive-pack after daemon restart.
// Wait for its final ref before deciding whether there is work to schedule.
func (s *Service) head(ctx context.Context, id string) (string, error) {
	return s.gitSHA(ctx, id, "head", `exec flock /var/lib/snx/repo.git git --git-dir=/var/lib/snx/repo.git for-each-ref --format='%(objectname)' refs/heads/main`)
}

func (s *Service) gitSHA(ctx context.Context, id, name, script string) (string, error) {
	var out strings.Builder
	h, err := s.host.Run(ctx, id, Process{Dir: "/", Argv: []string{"/bin/sh", "-ec", script, name}, Stdout: &out, Stderr: io.Discard})
	if err != nil {
		return "", err
	}
	code, err := h.Wait()
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out.String())
	if code != 0 || (sha != "" && !fullSHA.MatchString(sha)) {
		return "", fmt.Errorf("invalid %s SHA (exit %d)", name, code)
	}
	return sha, nil
}
