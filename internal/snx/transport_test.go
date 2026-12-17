package snx

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"snx/internal/snc"
)

type testTransport struct {
	t       *testing.T
	server  *httptest.Server
	session *mcp.ClientSession
	outputs map[string]*jsonschema.Schema
}

func newTestTransport(t *testing.T, s *Service) *testTransport {
	t.Helper()
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	session := testMCP(t, server.URL)
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	outputs := map[string]*jsonschema.Schema{}
	for _, tool := range tools.Tools {
		c := jsonschema.NewCompiler()
		require.NoError(t, c.AddResource("urn:test", tool.OutputSchema))
		outputs[tool.Name], err = c.Compile("urn:test")
		require.NoError(t, err)
	}
	return &testTransport{t, server, session, outputs}
}

func (a *testTransport) request(method, path string, data []byte, status int) []byte {
	t := a.t
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, a.server.URL+"/api/v1"+path, bytes.NewReader(data))
	require.NoError(t, err)
	resp, err := a.server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, status, resp.StatusCode, string(raw))
	return raw
}

func (a *testTransport) tool(name string, args object, isError bool, dst any) {
	t := a.t
	t.Helper()
	res, err := a.session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.Equal(t, isError, res.IsError, "%v", res.StructuredContent)
	data, err := json.Marshal(res.StructuredContent)
	require.NoError(t, err)
	require.JSONEq(t, string(data), res.Content[0].(*mcp.TextContent).Text)
	if !isError {
		require.NoError(t, a.outputs[name].Validate(res.StructuredContent), name)
	}
	require.NoError(t, json.Unmarshal(data, dst))
}

func (a *testTransport) cli(input []byte, args ...string) []byte {
	t := a.t
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, snc.Run(t.Context(), args, a.server.URL, bytes.NewReader(input), &out))
	return out.Bytes()
}

func TestTransport(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	const command = "printf out; printf err >&2; exit 17"
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		c := exec.CommandContext(ctx, p.Argv[0], p.Argv[1:]...)
		c.Stdout, c.Stderr = p.Stdout, p.Stderr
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
	a := newTestTransport(t, f.s)
	path := "/sandboxes/" + id
	for _, transport := range []string{"http", "mcp", "cli"} {
		var fault Fault
		switch transport {
		case "mcp":
			a.tool("sandbox_create", object{}, true, &fault)
		case "cli":
			var out bytes.Buffer
			err := snc.Run(t.Context(), []string{"sandbox_create"}, a.server.URL, http.NoBody, &out)
			require.Error(t, err)
			require.Empty(t, out.String())
			require.NoError(t, json.Unmarshal([]byte(err.Error()), &fault))
		default:
			require.NoError(t, json.Unmarshal(a.request("POST", "/sandboxes", []byte("{}"), 400), &fault))
		}
		require.Equal(t, "invalid_argument", fault.Code)
		require.Contains(t, fault.Message, "template")
		require.NotNil(t, fault.Details)

		var result Execution
		var chunks []Event
		switch transport {
		case "mcp":
			var page Page
			a.tool("sandbox_exec", object{"id": id, "command": command}, false, &page)
			result, chunks = page.Execution, page.Chunks
		default:
			var data []byte
			if transport == "cli" {
				data = a.cli(nil, "sandbox_exec", "--id", id, "--command", command)
			} else {
				data = a.request("POST", path+"/exec", mustJSON(object{"command": command}), 200)
			}
			for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
				var event Event
				require.NoError(t, json.Unmarshal(line, &event))
				chunks = append(chunks, event)
			}
			require.Equal(t, "id", chunks[0].Type)
			last := chunks[len(chunks)-1]
			require.Equal(t, "exit", last.Type)
			result.ID, result.ExitCode = chunks[0].ID, last.ExitCode
		}
		require.NotEmpty(t, result.ID)
		require.NotNil(t, result.ExitCode)
		require.Equal(t, 17, *result.ExitCode)
		var stdout, stderr string
		for _, c := range chunks {
			switch c.Type {
			case "stdout":
				stdout += c.Data
			case "stderr":
				stderr += c.Data
			}
		}
		require.Equal(t, "out", stdout)
		require.Equal(t, "err", stderr)

		var started Execution
		switch transport {
		case "mcp":
			a.tool("sandbox_exec", object{"id": id, "command": command, "sync": false}, false, &started)
		case "cli":
			require.NoError(t, json.Unmarshal(a.cli(nil, "sandbox_exec", "--id", id, "--command", command, "--sync", "false"), &started))
		default:
			require.NoError(t, json.Unmarshal(a.request("POST", path+"/exec", mustJSON(object{"command": command, "sync": false}), 200), &started))
		}
		require.Equal(t, ExecutionRunning, started.State)
		require.NotEmpty(t, started.ID)
		require.Eventually(t, func() bool {
			page, err := f.s.Execution(t.Context(), id, started.ID, 0)
			return err == nil && page.Execution.State == ExecutionCompleted
		}, 3*time.Second, 10*time.Millisecond)
		var page Page
		switch transport {
		case "mcp":
			a.tool("sandbox_execution", object{"id": id, "exec_id": started.ID}, false, &page)
		case "cli":
			require.NoError(t, json.Unmarshal(a.cli(nil, "sandbox_execution", "--id", id, "--exec_id", started.ID), &page))
		default:
			require.NoError(t, json.Unmarshal(a.request("GET", path+"/executions/"+started.ID+"?cursor=0", nil, 200), &page))
		}
		require.Equal(t, 17, *page.Execution.ExitCode)
		require.Len(t, page.Chunks, 2)
		require.NotZero(t, page.NextCursor)
	}
}

// Exercise the guest framing and helper status, including failures before the first block.
type fileTransportHost struct{ *fakeHost }

func (h fileTransportHost) Upload(id, p string, src io.Reader) error {
	return transfer(h, id, "upload", p, src, nil)
}
func (h fileTransportHost) Download(id, p string, dst io.Writer) error {
	return transfer(h, id, "download", p, nil, dst)
}
func (h fileTransportHost) Run(ctx context.Context, id string, p Process) (Handle, error) {
	if h.run != nil {
		return h.run(ctx, p)
	}
	return fakeHandle{wait: func() (int, error) {
		return FileExitCode(fileCommand(h.fileRoot(id), p.Argv[1:], p.Stdin, p.Stdout)), nil
	}}, nil
}

func TestTransportFilesLateFailure(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	f.s.host = fileTransportHost{f.host}
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			// The helper fails after crossing the inline limit, before the final block.
			_, err := blockWriter{p.Stdout}.Write(make([]byte, 65537))
			return 17, err
		}}, nil
	}
	a := newTestTransport(t, f.s)
	var failure Fault
	a.tool("sandbox_download", object{"id": id, "path": "/tmp/partial"}, true, &failure)
	require.Equal(t, "incus_unavailable", failure.Code)
	require.Contains(t, failure.Message, "snx-file download exit 17")
}

func TestTransportFiles(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	f.s.host = fileTransportHost{f.host}
	a := newTestTransport(t, f.s)
	path := "/tmp/report +?&.bin"
	endpoint := "/sandboxes/" + id + "/files?path=" + url.QueryEscape(path)
	inline := bytes.Repeat([]byte{0, 255}, 32768)
	large := append(bytes.Clone(inline), 42)
	args := object{"id": id, "path": path}
	var link struct{ Method, URL string }
	for _, data := range [][]byte{nil, large} {
		if data != nil {
			args["data_base64"] = base64.StdEncoding.EncodeToString(data)
		}
		a.tool("sandbox_upload", args, false, &link)
		require.Equal(t, "PUT", link.Method)
		require.Equal(t, "http://"+f.s.cfg.Listen+"/api/v1"+endpoint, link.URL)
	}
	for _, data := range [][]byte{{}, inline} {
		args["data_base64"] = base64.StdEncoding.EncodeToString(data)
		var ack object
		a.tool("sandbox_upload", args, false, &ack)
		require.Equal(t, id, ack["id"])
		require.Equal(t, data, a.request("GET", endpoint, nil, 200))
		require.Equal(t, string(data), string(a.cli(nil, "sandbox_download", "--id", id, "--path", path)))
		delete(args, "data_base64")
		var payload object
		a.tool("sandbox_download", args, false, &payload)
		require.Equal(t, base64.StdEncoding.EncodeToString(data), payload["data_base64"])
	}
	a.request("PUT", endpoint, large, 200)
	a.tool("sandbox_download", args, false, &link)
	require.Equal(t, "GET", link.Method)
	require.Contains(t, link.URL, "path=")
	require.Equal(t, "http://"+f.s.cfg.Listen+"/api/v1"+endpoint, link.URL)
	require.Equal(t, large, a.request("GET", endpoint, nil, 200))
	for _, data := range [][]byte{{}, large} {
		var ack object
		require.NoError(t, json.Unmarshal(a.cli(data, "sandbox_upload", "--id", id, "--path", path), &ack))
		require.Equal(t, id, ack["id"])
		require.Equal(t, string(data), string(a.cli(nil, "sandbox_download", "--id", id, "--path", path)))
	}
	a.request("GET", "/sandboxes/"+id+"/files?path=/tmp/missing", nil, 404)
	a.request("PUT", "/sandboxes/"+id+"/files?path=/workspace/a", nil, 400)
	a.request("GET", "/sandboxes/"+id+"/files?path=/tmp", nil, 400)
	a.request("PUT", "/sandboxes/"+id+"/files?path=/missing/dir/a", []byte("x"), 404)
	var failure Fault
	a.tool("sandbox_download", object{"id": id, "path": "/tmp/missing"}, true, &failure)
	require.Equal(t, "not_found", failure.Code)
	require.Contains(t, failure.Message, "/tmp/missing")
	var out bytes.Buffer
	err := snc.Run(t.Context(), []string{"sandbox_download", "--id", id, "--path", "/tmp/missing"}, a.server.URL, http.NoBody, &out)
	require.Error(t, err)
	require.Empty(t, out.String())
	require.JSONEq(t, string(mustJSON(&failure)), err.Error())
}

func TestTransportLifecycle(t *testing.T) {
	f := fixture(t)
	cfg := f.s.cfg
	cfg.Defaults = Limits{CPU: 2, RAM: "2GiB", Disk: "3GiB", GPU: true, TTL: "2h"}
	cfg.GPUPCI = "test-gpu"
	f.host.info.GPUs = []string{cfg.GPUPCI}
	s := NewWithContext(t.Context(), f.db, f.host, cfg, f.s.now)
	a := newTestTransport(t, s)
	tools, err := a.session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	var spec object
	resp, err := a.server.Client().Get(a.server.URL + "/openapi.json")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&spec))
	create := spec["components"].(object)["schemas"].(object)["Create"].(object)
	for _, tool := range tools.Tools {
		if tool.Name == "sandbox_create" {
			require.JSONEq(t, string(mustJSON(testResolve(t, spec, create))), string(mustJSON(tool.InputSchema)))
		}
	}
	var defaults object
	require.NoError(t, json.Unmarshal(mustJSON(cfg.Defaults), &defaults))
	for k, v := range defaults {
		require.Equal(t, v, create["properties"].(object)[k].(object)["default"])
	}
	var info Info
	a.tool("runner_info", object{}, false, &info)
	require.Equal(t, cfg.Defaults, info.Defaults)
	require.JSONEq(t, string(mustJSON(info)), string(a.cli(nil, "runner_info")))
	var list object
	a.tool("image_list", object{}, false, &list)
	var box sandboxResult
	a.tool("sandbox_create", object{"template": "ubuntu-base", "publish": []object{{"port": 8000, "protocol": "tcp"}}}, false, &box)
	require.Equal(t, cfg.Defaults, box.Limits)
	require.Len(t, box.Ports, 1)
	require.NotEmpty(t, box.GitURL)
	id := object{"id": box.ID}
	a.tool("sandbox_list", object{}, false, &list)
	require.Len(t, list["items"], 1)
	a.tool("sandbox_inspect", id, false, &box)
	a.tool("sandbox_ports", id, false, &list)
	require.Len(t, list["items"], 1)
	var ack object
	a.tool("sandbox_unpublish", object{"id": box.ID, "port_id": box.Ports[0].ID}, false, &ack)
	var port Port
	a.tool("sandbox_publish", object{"id": box.ID, "name": "web", "port": 8000, "protocol": "tcp"}, false, &port)
	require.Equal(t, "web", port.Name)
	a.tool("sandbox_set_ttl", object{"id": box.ID, "ttl": 0}, false, &box)
	require.Nil(t, box.ExpiresAt)
	var failure Fault
	a.tool("sandbox_retry", id, true, &failure)
	require.Equal(t, "conflict", failure.Code)
	for _, action := range []string{"stop", "start", "remove"} {
		a.tool("sandbox_"+action, id, false, &ack)
		require.Equal(t, box.ID, ack["id"])
	}
	a.request("GET", "/sandboxes/"+box.ID, nil, 404)
}

func TestTransportWait(t *testing.T) {
	f := fixture(t)
	a := newTestTransport(t, f.s)
	var box, got sandboxResult
	a.tool("sandbox_create", object{"template": "ubuntu-base", "publish": []object{{"port": 8000, "protocol": "tcp"}}}, false, &box)
	id := box.ID
	a.tool("sandbox_wait", object{"id": id}, false, &got)
	require.Equal(t, box, got)
	path := "/sandboxes/" + id + "/wait"
	for _, query := range []string{"sha=", "sha=abc", "sha=" + strings.Repeat("A", 40), "timeout=", "timeout=0s", "timeout=-1s", "timeout=bad"} {
		var failure Fault
		require.NoError(t, json.Unmarshal(a.request("GET", path+"?"+query, nil, 400), &failure))
		require.Equal(t, "invalid_argument", failure.Code)
	}
	sha := strings.Repeat("b", 40)
	checkFailure := func(code string, state WorkspaceState) {
		t.Helper()
		var failure Fault
		a.tool("sandbox_wait", object{"id": id, "sha": sha, "timeout": "100ms"}, true, &failure)
		require.Equal(t, code, failure.Code)
		require.Equal(t, "running", failure.Details["state"])
		require.Equal(t, string(state), failure.Details["workspace"].(object)["state"])
		raw := a.request("GET", path+"?sha="+sha+"&timeout=100ms", nil, 409)
		require.JSONEq(t, string(mustJSON(failure)), string(raw))
	}
	checkFailure("timeout", WorkspaceEmpty)
	f.host.exits["post-init"] = []int{17}
	require.Error(t, f.prepare(t, id, sha))
	checkFailure("conflict", WorkspaceFailed)
	_, err := f.s.Retry(t.Context(), id)
	require.NoError(t, err)
	a.tool("sandbox_inspect", object{"id": id}, false, &box)
	a.tool("sandbox_wait", object{"id": id, "sha": sha}, false, &got)
	require.Equal(t, box, got)
	require.JSONEq(t, string(mustJSON(box)), string(a.cli(nil, "sandbox_wait", "--id", id, "--sha", sha)))
}

func TestTransportErrors(t *testing.T) {
	f := fixture(t)
	a := newTestTransport(t, f.s)
	for _, input := range []string{`{"ram":"9999GiB","template":"ubuntu-base"}`, `{"gpu":true,"template":"ubuntu-base"}`} {
		var httpFault, mcpFault Fault
		require.NoError(t, json.Unmarshal(a.request("POST", "/sandboxes", []byte(input), 409), &httpFault))
		var args object
		require.NoError(t, json.Unmarshal([]byte(input), &args))
		a.tool("sandbox_create", args, true, &mcpFault)
		require.Equal(t, "insufficient_resources", httpFault.Code)
		require.Equal(t, httpFault.Code, mcpFault.Code)
		require.Equal(t, httpFault.Details, mcpFault.Details)
		require.Contains(t, httpFault.Details, "requested")
		require.Contains(t, httpFault.Details, "available")
	}
	f.host.probeErr = errors.New("probe failed")
	a.request("POST", "/sandboxes", []byte(`{"template":"ubuntu-base"}`), 503)
	f.host.probeErr = os.ErrNotExist
	a.request("POST", "/sandboxes", []byte(`{"template":"ubuntu-base"}`), 503)
	a.request("POST", "/sandboxes/test/exec", []byte(`{"id":"other","command":"echo"}`), 400)
	a.request("GET", "/sandboxes/test/executions/a?cursor=bad", nil, 400)
	a.request("GET", "/sandboxes/test/executions/a?cursor=0&cursor=1", nil, 400)
	a.request("POST", "/sandboxes", []byte(`{"template":"ubuntu-base","unknown":1}`), 400)
}

func TestTransportGit(t *testing.T) {
	s, gitURL, repo := gitFixture(t)
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	suffix := strings.Split(gitURL, "/git/")[1]
	_, err := clientGit(t, repo, "push", server.URL+"/git/"+suffix, "HEAD:refs/heads/main")
	require.NoError(t, err)
	sha, err := clientGit(t, repo, "rev-parse", "HEAD")
	require.NoError(t, err)
	waitReady(t, s, strings.TrimSuffix(suffix, ".git"), sha)
}

func TestTransportDisconnect(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	release := make(chan struct{})
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			select {
			case <-release:
				return 17, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}}, nil
	}
	server := httptest.NewServer(f.s.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/v1/sandboxes/"+id+"/exec", strings.NewReader(`{"command":"wait"}`))
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, "application/x-ndjson", resp.Header.Get("Content-Type"))
	var first Event
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&first))
	require.Equal(t, "id", first.Type)
	cancel()
	require.NoError(t, resp.Body.Close())
	close(release)
	require.Eventually(t, func() bool {
		page, err := f.s.Execution(t.Context(), id, first.ID, 0)
		return err == nil && page.Execution.ExitCode != nil && *page.Execution.ExitCode == 17
	}, 3*time.Second, 10*time.Millisecond)
}

func TestExecIncusUnavailable(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	host := NewIncusHost(f.s.cfg)
	host.socket = t.TempDir() + "/missing.socket"
	f.s.host = host
	a := newTestTransport(t, f.s)
	for _, sync := range []bool{true, false} {
		for _, viaMCP := range []bool{false, true} {
			var failure Fault
			if viaMCP {
				a.tool("sandbox_exec", object{"id": id, "command": "true", "sync": sync}, true, &failure)
			} else {
				require.NoError(t, json.Unmarshal(a.request("POST", "/sandboxes/"+id+"/exec", mustJSON(object{"command": "true", "sync": sync}), 503), &failure))
			}
			require.Equal(t, "incus_unavailable", failure.Code)
			require.Contains(t, failure.Message, "missing.socket")
			require.True(t, strings.HasPrefix(failure.ID, "exec-"))
			page, err := f.s.Execution(t.Context(), id, failure.ID, 0)
			require.NoError(t, err)
			require.Equal(t, ExecutionFailed, page.Execution.State)
			require.NotNil(t, page.Execution.FinishedAt)
		}
	}
}

func TestExecUTF8(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	prefix := strings.Repeat("x", (32<<10)-1)
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			out, errText := "🧪", "тест"
			for _, part := range []struct {
				w    io.Writer
				text string
			}{
				{p.Stdout, prefix + "€" + out[:1]}, {p.Stderr, errText[:1]}, {p.Stdout, out[1:3]},
				{p.Stderr, errText[1:]}, {p.Stdout, out[3:]},
			} {
				if _, err := io.WriteString(part.w, part.text); err != nil {
					return 0, err
				}
			}
			return 0, nil
		}}, nil
	}
	a := newTestTransport(t, f.s)
	var page Page
	a.tool("sandbox_exec", object{"id": id, "command": "test"}, false, &page)
	var out, stderr strings.Builder
	for _, c := range page.Chunks {
		if c.Type == "stdout" {
			out.WriteString(c.Data)
		} else {
			stderr.WriteString(c.Data)
		}
	}
	require.True(t, strings.HasPrefix(out.String(), prefix))
	require.Equal(t, "€🧪", strings.TrimPrefix(out.String(), prefix))
	require.Equal(t, "тест", stderr.String())
	require.EqualValues(t, 1+out.Len()+stderr.Len(), page.NextCursor)
}
