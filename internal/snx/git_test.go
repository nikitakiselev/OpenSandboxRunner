package snx

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Substitute the guest filesystem in SNX scripts. Never execute an image hook
// or pick up the developer's credential helpers or repository configuration.
func gitFixture(t *testing.T) (*Service, string, string) {
	t.Helper()
	return gitFixtureWithHeadFailure(t, false)
}

func gitFixtureWithHeadFailure(t *testing.T, failHead bool) (*Service, string, string) {
	t.Helper()
	f := fixture(t)
	root, repo := t.TempDir(), t.TempDir()
	f.host.guestDir = root
	require.NoError(t, os.MkdirAll(root+"/var/lib/snx/trees/empty", 0755))
	require.NoError(t, os.Symlink(root+"/var/lib/snx/trees/empty", root+"/workspace"))
	replace := strings.NewReplacer("/var/lib/snx", root+"/var/lib/snx", "/.snx-", root+"/.snx-", "/workspace", root+"/workspace")
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		if len(p.Argv) >= 4 && p.Argv[3] == "head" && failHead {
			failHead = false
			return nil, errors.New("temporary exec failure")
		}
		if len(p.Argv) >= 4 && strings.HasPrefix(p.Argv[3], "post-") {
			return fakeHandle{wait: func() (int, error) { return 0, nil }}, nil
		}
		for i, s := range p.Argv {
			p.Argv[i] = replace.Replace(s)
		}
		c := exec.CommandContext(ctx, p.Argv[0], p.Argv[1:]...)
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "GIT_CONFIG_NOSYSTEM=1"}
		for k, v := range p.Env {
			c.Env = append(c.Env, k+"="+replace.Replace(v))
		}
		c.Dir = replace.Replace(p.Dir)
		if c.Dir == "/" {
			c.Dir = root
		}
		c.Stdin, c.Stdout, c.Stderr = p.Stdin, p.Stdout, p.Stderr
		if err := c.Start(); err != nil {
			return nil, err
		}
		return fakeHandle{wait: func() (int, error) {
			err := c.Wait()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return exit.ExitCode(), nil
			}
			return 0, err
		}}, nil
	}
	id := f.running(t)
	server := httptest.NewServer(f.s.Git())
	t.Cleanup(server.Close)
	for _, cmd := range [][]string{
		{"init", "-q", "-b", "topic"},
		{"config", "user.name", "test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-qm", "first"},
		{"commit", "--allow-empty", "-qm", "second"},
	} {
		_, err := clientGit(t, repo, cmd...)
		require.NoError(t, err)
	}
	return f.s, server.URL + "/git/" + id + ".git", repo
}

func clientGit(t *testing.T, repo string, args ...string) (string, error) {
	t.Helper()
	c := exec.CommandContext(t.Context(), "git", args...)
	c.Dir = repo
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + repo, "GIT_CONFIG_NOSYSTEM=1"}
	out, err := c.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func waitReady(t *testing.T, s *Service, id, sha string) {
	t.Helper()
	require.Eventually(t, func() bool {
		b, e := s.Inspect(t.Context(), id)
		var n int
		return e == nil && b.Workspace.State == WorkspaceReady && b.Workspace.ActiveSHA == sha && s.db.sql.QueryRow("SELECT count(*) FROM operations WHERE id=?", id).Scan(&n) == nil && n == 0
	}, 5*time.Second, 10*time.Millisecond)
}

func TestGitPush(t *testing.T) {
	ctx := t.Context()
	s, url, repo := gitFixture(t)
	id := strings.TrimSuffix(path.Base(url), ".git")
	push := func(ref string) error { _, err := clientGit(t, repo, "push", url, ref); return err }
	require.Error(t, push("HEAD:refs/heads/topic"))
	_, err := clientGit(t, repo, "push", url, "HEAD:refs/heads/main", "HEAD:refs/tags/bad")
	require.Error(t, err)
	require.NoError(t, push("HEAD:refs/heads/main"))
	sha, err := clientGit(t, repo, "rev-parse", "HEAD")
	require.NoError(t, err)
	waitReady(t, s, id, sha)
	require.Error(t, push("+HEAD~1:refs/heads/main"))
	require.Error(t, push(":refs/heads/main"))
	actual, err := s.head(ctx, id)
	require.NoError(t, err)
	require.Equal(t, sha, actual)
	b, err := s.Inspect(ctx, id)
	require.NoError(t, err)
	initHook := b.Workspace.Hooks["post-init"]
	// Exceed Git's HTTP postBuffer to force a probe and chunked upload.
	blob := make([]byte, 2<<20)
	rand.Read(blob)
	require.NoError(t, os.WriteFile(repo+"/blob", blob, 0644))
	_, err = clientGit(t, repo, "add", "blob")
	require.NoError(t, err)
	_, err = clientGit(t, repo, "commit", "-qm", "large")
	require.NoError(t, err)
	require.NoError(t, push("HEAD:refs/heads/main"))
	sha, err = clientGit(t, repo, "rev-parse", "HEAD")
	require.NoError(t, err)
	waitReady(t, s, id, sha)
	b, err = s.Inspect(ctx, id)
	require.NoError(t, err)
	require.NotEmpty(t, initHook)
	require.Equal(t, initHook, b.Workspace.Hooks["post-init"])
	require.NoError(t, s.Stop(ctx, id))
	require.NoError(t, s.Start(ctx, id))
	waitReady(t, s, id, sha)
}

func TestRefCrash(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	a := strings.Repeat("a", 40)
	f.host.refs[id] = a
	f.reopen(t)
	require.NoError(t, f.s.Recover(ctx))
	s, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, a, s.Workspace.RequestedSHA)
	waitReady(t, f.s, id, a)
	_, err = f.db.sql.Exec("UPDATE workspace SET phase='post-init',state='initializing',init_ok=0 WHERE id=?", id)
	require.NoError(t, err)
	n := f.host.calls["post-init"]
	f.reopen(t)
	require.NoError(t, f.s.Recover(ctx))
	s, err = f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceFailed, s.Workspace.State)
	require.Equal(t, n, f.host.calls["post-init"])
}

func TestBusyPush(t *testing.T) {
	ctx := t.Context()
	s, url, repo := gitFixture(t)
	id := strings.TrimSuffix(path.Base(url), ".git")
	_, release, err := s.claim(ctx, id, "exec")
	require.NoError(t, err)
	defer release()
	_, err = clientGit(t, repo, "push", url, "HEAD:refs/heads/main")
	require.ErrorContains(t, err, "409")
	body := strings.NewReader("unread")
	w := httptest.NewRecorder()
	s.Git().ServeHTTP(w, httptest.NewRequest(http.MethodPost, url+"/git-receive-pack", body))
	require.Equal(t, http.StatusConflict, w.Code)
	require.Equal(t, 6, body.Len())
	sha, err := s.head(ctx, id)
	require.NoError(t, err)
	require.Empty(t, sha)
}

func TestGitRoutes(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	for _, target := range []string{id + ".git/info/refs?service=git-upload-pack", id + ".git/git-upload-pack", id + ".git/HEAD", "unknown.git/info/refs?service=git-receive-pack"} {
		w := httptest.NewRecorder()
		f.s.Git().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/git/"+target, nil))
		require.Equal(t, http.StatusNotFound, w.Code)
	}
}

func TestRecoverReceive(t *testing.T) {
	for _, stage := range []string{"receive", "queued", "workspace", "start"} {
		t.Run(stage, func(t *testing.T) {
			ctx, f := t.Context(), fixture(t)
			id := f.running(t)
			a := strings.Repeat("a", 40)
			f.host.refs[id] = a
			owner, _, err := f.s.claim(ctx, id, "receive")
			require.NoError(t, err)
			if stage == "queued" || stage == "workspace" {
				_, err = f.db.sql.Exec("UPDATE workspace SET phase='checkout',requested_sha=?,state='preparing' WHERE id=?", a, id)
				require.NoError(t, err)
			}
			if stage == "workspace" {
				require.NoError(t, f.s.beginPrepare(ctx, id, owner))
			}
			if stage == "start" {
				require.NoError(t, f.s.Stop(ctx, id))
				require.NoError(t, f.s.Start(ctx, id))
			} else {
				f.reopen(t)
				require.NoError(t, f.s.Recover(ctx))
			}
			waitReady(t, f.s, id, a)
			require.Equal(t, 1, f.host.calls["post-init"])
		})
	}
}

func TestRecoverActivate(t *testing.T) {
	for _, stage := range []string{"first", "next", "uncertain"} {
		t.Run(stage, func(t *testing.T) {
			ctx, f := t.Context(), fixture(t)
			id := f.running(t)
			a := strings.Repeat("a", 40)
			op := "workspace"
			if stage == "uncertain" {
				op = "workspace-run"
			}
			_, _, err := f.s.claim(ctx, id, op)
			require.NoError(t, err)
			_, err = f.db.sql.Exec("UPDATE workspace SET requested_sha=?,phase='activate',state='preparing',init_ok=? WHERE id=?", a, stage == "next", id)
			require.NoError(t, err)
			f.host.refs[id], f.host.active[id] = a, a
			f.reopen(t)
			require.NoError(t, f.s.Recover(ctx))
			if stage == "uncertain" {
				_, _, err = f.s.claim(ctx, id, "exec")
				require.ErrorIs(t, err, ErrBusy)
				require.Zero(t, f.host.calls["post-init"])
				require.NoError(t, f.s.Stop(ctx, id))
				require.NoError(t, f.s.Start(ctx, id))
			}
			waitReady(t, f.s, id, a)
			require.Zero(t, f.host.calls["post-checkout"])
			if stage == "next" {
				require.Zero(t, f.host.calls["post-init"])
			} else {
				require.Equal(t, 1, f.host.calls["post-init"])
			}
		})
	}
}

type disconnectedClient struct{ *httptest.ResponseRecorder }

func (disconnectedClient) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestGitDisconnect(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	a := strings.Repeat("a", 40)
	ready := make(chan struct{})
	unblock := make(chan struct{})
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}()
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			if p.Env["REQUEST_METHOD"] == "POST" {
				fmt.Fprint(p.Stdout, "Content-Type: application/x-git-receive-pack-result\r\n\r\nstatus")
				fmt.Fprint(p.Stdout, "trailer")
				return 0, io.ErrUnexpectedEOF
			}
			switch p.Argv[3] {
			case "head":
				fmt.Fprintln(p.Stdout, a)
			case "post-init":
				close(ready)
				<-unblock
			}
			return 0, nil
		}}, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.s.Git().ServeHTTP(disconnectedClient{httptest.NewRecorder()}, httptest.NewRequest(http.MethodPost, "/git/"+id+".git/git-receive-pack", nil))
	}()
	for _, ch := range []chan struct{}{done, ready} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("request or preparation blocked")
		}
	}
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, a, b.Workspace.RequestedSHA)
	_, _, err = f.s.claim(ctx, id, "exec")
	require.ErrorIs(t, err, ErrBusy)
	close(unblock)
	waitReady(t, f.s, id, a)
}

func TestGitRelayStatus(t *testing.T) {
	w := httptest.NewRecorder()
	require.NoError(t, relayGit(w, strings.NewReader("Status: 415 Unsupported Media Type\r\nContent-Type: text/plain\r\n\r\ninvalid request")))
	require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	require.Empty(t, w.Header().Get("Status"))
	require.Equal(t, "text/plain", w.Header().Get("Content-Type"))
	require.Equal(t, "invalid request", w.Body.String())
}

func TestStartChecksRefBeforeAdmission(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	require.NoError(t, f.s.Stop(ctx, id))
	var state SandboxState
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			b, err := f.s.Inspect(ctx, id)
			state = b.State
			return 1, err
		}}, nil
	}
	require.Error(t, f.s.Start(ctx, id))
	require.Equal(t, Starting, state)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stopped, b.State)
	f.host.run = nil
	require.NoError(t, f.s.Start(ctx, id))
}

func TestGitRetryReceive(t *testing.T) {
	for _, stage := range []string{"head", "journal"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			s, url, repo := gitFixtureWithHeadFailure(t, stage == "head")
			id := strings.TrimSuffix(path.Base(url), ".git")
			sha, err := clientGit(t, repo, "rev-parse", "HEAD")
			require.NoError(t, err)
			if stage == "journal" {
				_, err = s.db.sql.Exec(`CREATE TRIGGER reject_sha BEFORE UPDATE OF requested_sha ON workspace
    BEGIN SELECT RAISE(FAIL,'temporary journal failure'); END`)
				require.NoError(t, err)
			}
			_, err = clientGit(t, repo, "push", url, "HEAD:refs/heads/main")
			require.NoError(t, err)
			if stage == "journal" {
				_, _, err = s.claim(ctx, id, "exec")
				require.ErrorIs(t, err, ErrBusy)
				_, err = s.db.sql.Exec("DROP TRIGGER reject_sha")
				require.NoError(t, err)
			}
			waitReady(t, s, id, sha)
		})
	}
}

func TestRecoverLiveDelivery(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	sha := strings.Repeat("a", 40)
	entered, finish := make(chan struct{}), make(chan struct{})
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		switch p.Argv[3] {
		case "head":
			fmt.Fprintln(p.Stdout, sha)
		case "post-init":
			return fakeHandle{wait: func() (int, error) {
				close(entered)
				select {
				case <-finish:
					return 0, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			}}, nil
		}
		return fakeHandle{wait: func() (int, error) { return 0, nil }}, nil
	}
	attempt, cancel := context.WithCancel(ctx)
	require.NoError(t, f.s.Recover(attempt))
	cancel()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("delivery did not survive end of recovery attempt")
	}
	err := f.s.Recover(ctx)
	b, inspectErr := f.s.Inspect(ctx, id)
	close(finish)
	require.NoError(t, err)
	require.NoError(t, inspectErr)
	require.Equal(t, WorkspaceInitializing, b.Workspace.State)
	waitReady(t, f.s, id, sha)
	var count int
	require.NoError(t, f.db.sql.QueryRow("SELECT count(*) FROM executions WHERE command='post-init' AND exit_code=0").Scan(&count))
	require.Equal(t, 1, count)
	_, err = f.s.Retry(ctx, id)
	require.Error(t, err)
}

func TestRecoverProbeTimeout(t *testing.T) {
	for _, step := range []string{"head", "active"} {
		t.Run(step, func(t *testing.T) {
			ctx, f := t.Context(), fixture(t)
			id := f.running(t)
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			f.host.run = func(probe context.Context, p Process) (Handle, error) {
				return fakeHandle{wait: func() (int, error) {
					if p.Argv[3] == step {
						cancel()
						select {
						case <-probe.Done():
							return 0, probe.Err()
						default:
							t.Fatal("probe ignored recovery cancellation")
						}
					}
					return 0, nil
				}}, nil
			}
			require.ErrorIs(t, f.s.Recover(attempt), ErrRecoveryBlocked)
			b, err := f.s.Inspect(ctx, id)
			require.NoError(t, err)
			require.Equal(t, Running, b.State)
			f.host.run = nil
			sha := strings.Repeat("a", 40)
			f.host.refs[id] = sha
			require.NoError(t, f.s.Recover(ctx))
			waitReady(t, f.s, id, sha)
		})
	}
}
