package snx

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func uploadRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { root.Close() })
	require.NoError(t, root.MkdirAll("var/lib/snx/trees/a", 0755))
	require.NoError(t, root.Mkdir("tmp", 0755))
	require.NoError(t, root.Symlink("../var/lib/snx/trees/a", "tmp/out"))
	return root
}

func TestUploadLink(t *testing.T) {
	root := uploadRoot(t)
	for _, p := range []string{"/tmp/out/x", "/workspace/x", "/var/lib/snx/repo.git/config", "/tmp/../workspace/x", "tmp/x", "/proc/x", "/sys/x", "/dev/x"} {
		require.Error(t, writeFile(root, p, strings.NewReader("bad")))
	}
	_, err := root.Stat("var/lib/snx/trees/a/x")
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NoError(t, writeFile(root, "/tmp/x", strings.NewReader("old")))
	require.Error(t, writeFile(root, "/tmp/x", iotest.ErrReader(io.ErrUnexpectedEOF)))
	data, err := root.ReadFile("tmp/x")
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	entries, err := fs.ReadDir(root.FS(), "tmp")
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

type readFunc func([]byte) (int, error)

func (read readFunc) Read(b []byte) (int, error) { return read(b) }

func TestLinkSwap(t *testing.T) {
	root := uploadRoot(t)
	require.NoError(t, root.Mkdir("tmp/in", 0755))
	dir, err := root.Open("tmp")
	require.NoError(t, err)
	defer dir.Close()
	fd := int(dir.Fd())
	// Move the real directory into place, then swap back after the
	// destination has been opened but before writing its first byte.
	swap := func() error { return unix.Renameat2(fd, "in", fd, "out", unix.RENAME_EXCHANGE) }
	require.NoError(t, swap())
	require.NoError(t, writeFile(root, "/tmp/out/x", readFunc(func(b []byte) (int, error) {
		require.NoError(t, swap())
		return copy(b, "safe"), io.EOF
	})))
	data, err := root.ReadFile("tmp/in/x")
	require.NoError(t, err)
	require.Equal(t, "safe", string(data))
	done := make(chan error, 1)
	go func() {
		for range 100 {
			if err := swap(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 100 {
		_ = writeFile(root, "/tmp/out/x", strings.NewReader("bad"))
	}
	require.NoError(t, <-done)
	_, err = root.Stat("var/lib/snx/trees/a/x")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestFileService(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id := f.running(t)
	const p = "/tmp/test"
	require.NoError(t, f.s.Upload(id, p, strings.NewReader("old")))
	require.ErrorIs(t, f.s.Upload(id, p, iotest.ErrReader(io.ErrUnexpectedEOF)), io.ErrUnexpectedEOF)
	_, _, err := f.s.claim(ctx, id, "upload")
	require.NoError(t, err)
	require.ErrorIs(t, f.s.Upload(id, p, strings.NewReader("bad")), ErrBusy)
	var out strings.Builder
	require.NoError(t, f.s.Download(id, p, &out))
	require.Equal(t, "old", out.String())
	require.NoError(t, f.s.Stop(ctx, id))
	require.NoError(t, f.s.Start(ctx, id))
	require.NoError(t, f.s.Upload(id, p, strings.NewReader("new")))
}

func TestFileTransfer(t *testing.T) {
	f := fixture(t)
	root := uploadRoot(t)
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			if err := fileCommand(root, p.Argv[1:], p.Stdin, p.Stdout); err != nil {
				return 1, nil
			}
			return 0, nil
		}}, nil
	}
	const p = "/tmp/a b"
	input := strings.Repeat("x\x00", 120000)
	require.NoError(t, transfer(f.host, "guest", "upload", p, strings.NewReader(input), nil))
	fail := io.MultiReader(strings.NewReader("incomplete"), iotest.ErrReader(io.ErrUnexpectedEOF))
	require.ErrorIs(t, transfer(f.host, "guest", "upload", p, fail, nil), io.ErrUnexpectedEOF)
	var out strings.Builder
	require.NoError(t, transfer(f.host, "guest", "download", p, nil, &out))
	require.Equal(t, input, out.String())
	require.ErrorIs(t, transfer(f.host, "guest", "download", p, nil, closedWriter{}), io.ErrClosedPipe)
	require.Error(t, transfer(f.host, "guest", "download", "/tmp", nil, io.Discard))
	require.NoError(t, root.Symlink("/var/lib/snx/trees/a", "workspace"))
	require.NoError(t, root.WriteFile("var/lib/snx/trees/a/test", []byte("ok"), 0600))
	require.NoError(t, transfer(f.host, "guest", "download", "/workspace/test", nil, io.Discard))
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) { return 0, nil }}, nil
	}
	require.ErrorIs(t, transfer(f.host, "guest", "download", p, nil, io.Discard), io.ErrUnexpectedEOF)
}

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestGitFileDownload(t *testing.T) {
	s, url, repo := gitFixture(t)
	id := strings.TrimSuffix(path.Base(url), ".git")
	require.NoError(t, os.WriteFile(repo+"/artifact", []byte("file"), 0644))
	_, err := clientGit(t, repo, "add", "artifact")
	require.NoError(t, err)
	_, err = clientGit(t, repo, "commit", "-qm", "artifact")
	require.NoError(t, err)
	_, err = clientGit(t, repo, "push", url, "HEAD:refs/heads/main")
	require.NoError(t, err)
	sha, err := clientGit(t, repo, "rev-parse", "HEAD")
	require.NoError(t, err)
	waitReady(t, s, id, sha)
	var out strings.Builder
	require.NoError(t, s.Download(id, "/workspace/artifact", &out))
	require.Equal(t, "file", out.String())
}
