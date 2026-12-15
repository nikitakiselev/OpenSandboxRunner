package snx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lxc/incus/client"
	"github.com/stretchr/testify/require"
)

func (f *testFixture) prepare(t *testing.T, id, sha string) error {
	t.Helper()
	ctx := t.Context()
	owner, release, err := f.s.claim(ctx, id, "prepare")
	require.NoError(t, err)
	defer release()
	return f.s.prepare(ctx, id, sha, owner)
}

func TestHookRetry(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.host.exits["post-init"] = []int{17, 0}
	require.Error(t, f.prepare(t, id, a))
	s, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, a, s.Workspace.ActiveSHA)
	require.Equal(t, WorkspaceFailed, s.Workspace.State)
	require.Equal(t, "post-init", s.Workspace.Phase)
	page, err := f.s.Execution(ctx, id, s.Workspace.Hooks["post-init"], 0)
	require.NoError(t, err)
	require.Equal(t, 17, *page.Execution.ExitCode)
	require.NotNil(t, page.Execution.FinishedAt)
	s, err = f.s.Retry(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, s.Workspace.State)
	require.Equal(t, 1, f.host.calls["post-checkout"])
	f.host.exits["post-checkout"] = []int{1, 0}
	require.Error(t, f.prepare(t, id, b))
	s, err = f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, a, s.Workspace.ActiveSHA)
	require.Equal(t, b, s.Workspace.RequestedSHA)
	require.NoError(t, f.prepare(t, id, b))
	require.Equal(t, 2, f.host.calls["post-init"])
	_, err = f.s.Retry(ctx, id)
	require.Error(t, err)
}

func TestPostCreateFailure(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	f.host.exits["post-create"] = []int{17, 0}
	s, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base"})
	require.NoError(t, err)
	require.NotEmpty(t, s.ID)
	require.Empty(t, s.GitURL)
	require.Equal(t, WorkspaceFailed, s.Workspace.State)
	require.Contains(t, s.Workspace.Error, "17")
	require.NoError(t, f.s.Stop(ctx, s.ID))
	require.NoError(t, f.s.Start(ctx, s.ID))
	require.Equal(t, 1, f.host.calls["post-create"])
	s, err = f.s.Retry(ctx, s.ID)
	require.NoError(t, err)
	require.NotEmpty(t, s.GitURL)
	require.Equal(t, WorkspaceEmpty, s.Workspace.State)
	require.Equal(t, 2, f.host.calls["post-create"])
	require.Equal(t, 1, f.host.calls["bootstrap"])
}

func TestHookUnknown(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			if strings.HasPrefix(p.Dir, "/var/lib/snx/trees/") && p.Env["SNX_SHA"] != "" {
				fmt.Fprint(p.Stdout, "first")
				fmt.Fprint(p.Stderr, "second")
				return 0, errors.New("connection lost")
			}
			return 0, nil
		}}, nil
	}
	require.Error(t, f.prepare(t, id, strings.Repeat("a", 40)))
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	page, err := f.s.Execution(ctx, id, b.Workspace.Hooks["post-checkout"], 0)
	require.NoError(t, err)
	require.Equal(t, ExecutionInterrupted, page.Execution.State)
	require.Len(t, page.Chunks, 2)
	require.Equal(t, "stdout", page.Chunks[0].Type)
	require.Equal(t, "stderr", page.Chunks[1].Type)
	_, err = f.s.Retry(ctx, id)
	require.ErrorIs(t, err, ErrBusy)
	require.NoError(t, f.s.Stop(ctx, id))
	f.host.run = nil
	require.NoError(t, f.s.Start(ctx, id))
	b, err = f.s.Retry(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, b.Workspace.State)
}

func TestHookNewSHABeforeInit(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	f.host.exits["post-init"] = []int{17, 0}
	require.Error(t, f.prepare(t, id, strings.Repeat("a", 40)))
	require.NoError(t, f.prepare(t, id, strings.Repeat("b", 40)))
	require.Equal(t, 2, f.host.calls["post-init"])
}

func TestCheckoutVerification(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	git := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git(t, root, "init", "-q")
	require.NoError(t, os.WriteFile(root+"/file", []byte("original"), 0644))
	require.NoError(t, os.Symlink("file", root+"/link"))
	git(t, root, "add", ".")
	git(t, root, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-qm", "test")
	sha := git(t, root, "rev-parse", "HEAD")
	git(t, root, "clone", "--bare", ".", "repo.git")
	for name, change := range map[string]string{
		"clean":    "touch untracked",
		"mode":     "git config core.filemode false; chmod +x file",
		"link":     "git config core.symlinks false; rm link; printf file >link",
		"deleted":  "rm file",
		"staged":   "printf staged >file; git add file; printf original >file",
		"modified": "printf changed >file",
		"hidden":   "git update-index --skip-worktree file; printf changed >file",
		"gitlink":  "git update-index --add --cacheinfo 160000,$1,module",
	} {
		t.Run(name, func(t *testing.T) {
			dir := root + "/tree-" + name
			git(t, root, "--git-dir=repo.git", "config", "core.symlinks", "true")
			git(t, root, "--git-dir=repo.git", "config", "core.filemode", "true")
			git(t, root, "--git-dir=repo.git", "worktree", "add", "--detach", dir, sha)
			script := change + "\n" + verifyScript
			cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", script, "verify", sha)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if name == "clean" {
				require.NoError(t, err, string(out))
			} else {
				require.Error(t, err, string(out))
			}
		})
	}
}

func TestPruneStopped(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.stopErr = errors.New("not stopped")
	require.Error(t, f.s.Stop(ctx, id))
	require.Zero(t, f.host.calls["prune"])
	f.host.stopErr = nil
	f.host.pruneErr = errors.New("rootfs unavailable")
	require.ErrorIs(t, f.s.Stop(ctx, id), f.host.pruneErr)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stopped, b.State)
	require.Contains(t, b.Error, "rootfs unavailable")
	f.host.pruneErr = nil
	f.reopen(t)
	require.NoError(t, f.s.Recover(ctx))
	require.Equal(t, 2, f.host.calls["prune"])
	require.NoError(t, f.s.Start(ctx, id))
	require.NoError(t, f.s.Recover(ctx))
	require.Equal(t, 2, f.host.calls["prune"])
}

type treeFiles struct{ root string }

func (fs treeFiles) GetInstanceFile(id, p string) (io.ReadCloser, *incus.InstanceFileResponse, error) {
	full := fs.root + p
	info, err := os.Lstat(full)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		dest, err := os.Readlink(full)
		return io.NopCloser(strings.NewReader(dest)), &incus.InstanceFileResponse{Type: "symlink"}, err
	}
	if !info.IsDir() {
		r, err := os.Open(full)
		return r, &incus.InstanceFileResponse{Type: "file"}, err
	}
	listing, err := os.ReadDir(full)
	resp := &incus.InstanceFileResponse{Type: "directory"}
	for _, entry := range listing {
		resp.Entries = append(resp.Entries, entry.Name())
	}
	return nil, resp, err
}
func (fs treeFiles) DeleteInstanceFile(id, p string) error { return os.Remove(fs.root + p) }

func TestPruneUsesLink(t *testing.T) {
	root := t.TempDir()
	active, old := "snx-"+strings.Repeat("a", 32), "snx-"+strings.Repeat("b", 32)
	trees, meta := "/var/lib/snx/trees/", "/var/lib/snx/repo.git/worktrees/"
	for _, name := range []string{active, old, "foreign"} {
		for _, base := range []string{trees, meta} {
			require.NoError(t, os.MkdirAll(root+base+name, 0755))
		}
		require.NoError(t, os.WriteFile(root+meta+name+"/gitdir", []byte(trees+name+"/.git\n"), 0644))
	}
	require.NoError(t, os.Symlink(root+trees+active, root+trees+old+"/link"))
	require.NoError(t, os.Symlink(trees+"missing", root+"/workspace"))
	require.Error(t, pruneTrees(treeFiles{root}, "sandbox"))
	require.DirExists(t, root+trees+old)
	require.NoError(t, os.Remove(filepath.Join(root, "workspace")))
	require.NoError(t, os.Symlink(trees+active, root+"/workspace"))
	require.NoError(t, pruneTrees(treeFiles{root}, "sandbox"))
	for _, base := range []string{trees, meta} {
		require.DirExists(t, root+base+active)
		require.DirExists(t, root+base+"foreign")
		require.NoDirExists(t, root+base+old)
	}
}

func TestRecoverPruneFailure(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	require.NoError(t, f.s.Stop(ctx, id))
	f.host.pruneErr = errors.New("rootfs offline")
	f.reopen(t)
	require.ErrorIs(t, f.s.Recover(ctx), f.host.pruneErr)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stopped, b.State)
	require.Contains(t, b.Error, "rootfs offline")
	require.NoError(t, f.s.Start(ctx, id))
}

func TestRecoverFinishedInit(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	sha := strings.Repeat("a", 40)
	require.NoError(t, f.s.reserveOperation(ctx, id, "workspace", "owner", nil))
	_, err := f.db.sql.Exec("UPDATE workspace SET phase='post-init',state='initializing',active_sha=?,requested_sha=? WHERE id=?", sha, sha, id)
	require.NoError(t, err)
	require.NoError(t, f.s.beginStep(ctx, id, "owner", "hook-1", "post-init"))
	require.NoError(t, f.s.finishStep(id, "owner", "hook-1", ExecutionCompleted, new(0)))
	// A crash between journaling a successful post-init and releasing its claim.
	f.host.refs[id], f.host.active[id] = sha, sha
	f.reopen(t)
	require.NoError(t, f.s.Recover(ctx))
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, b.Workspace.State)
	require.NoError(t, f.prepare(t, id, strings.Repeat("b", 40)))
	require.Zero(t, f.host.calls["post-init"])
}

func TestWorkspaceDiskError(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			fmt.Fprint(p.Stderr, "fatal: Disk quota exceeded")
			return 128, nil
		}}, nil
	}
	require.ErrorContains(t, f.prepare(t, id, strings.Repeat("a", 40)), "stop/start")
}

func TestWorkspaceEnvironment(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	sha := strings.Repeat("a", 40)
	var hooks []Process
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		if strings.HasPrefix(p.Argv[3], "post-") {
			hooks = append(hooks, p)
		}
		return fakeHandle{wait: func() (int, error) { return 0, nil }}, nil
	}
	id := f.running(t)
	require.NoError(t, f.prepare(t, id, sha))
	require.Len(t, hooks, 3)
	require.Equal(t, "/workspace", hooks[0].Dir)
	require.Equal(t, map[string]string{"SNX_ID": id, "SNX_WORKSPACE": "/workspace"}, hooks[0].Env)
	require.Regexp(t, "^/var/lib/snx/trees/snx-[a-f0-9]{32}$", hooks[1].Dir)
	require.Equal(t, "/workspace", hooks[2].Dir)
	for _, p := range hooks[1:] {
		require.Equal(t, map[string]string{"SNX_ID": id, "SNX_WORKSPACE": p.Dir, "SNX_SHA": sha, "SNX_PORTS_JSON": "[]"}, p.Env)
	}
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, b.Workspace.State)
}

func TestPruneRefusesSymlinkParent(t *testing.T) {
	root := t.TempDir()
	name := "snx-" + strings.Repeat("a", 32)
	outside := root + "/other"
	require.NoError(t, os.MkdirAll(outside+"/trees/"+name, 0755))
	require.NoError(t, os.MkdirAll(outside+"/trees/empty", 0755))
	require.NoError(t, os.MkdirAll(root+"/var/lib", 0755))
	require.NoError(t, os.Symlink(outside, root+"/var/lib/snx"))
	require.NoError(t, os.Symlink("/var/lib/snx/trees/empty", root+"/workspace"))
	require.Error(t, pruneTrees(treeFiles{root}, "sandbox"))
	require.DirExists(t, outside+"/trees/"+name)
}

func TestPrepareRejectsStaleClaim(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	owner, release, err := f.s.claim(ctx, id, "prepare")
	require.NoError(t, err)
	require.NoError(t, f.s.Stop(ctx, id))
	require.NoError(t, f.s.Start(ctx, id))
	_, next, err := f.s.claim(ctx, id, "receive")
	require.NoError(t, err)
	defer next()
	release()
	require.ErrorIs(t, f.s.prepare(ctx, id, strings.Repeat("a", 40), owner), ErrBusy)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceEmpty, b.Workspace.State)
	require.Empty(t, b.Workspace.RequestedSHA)
	var phase string
	require.NoError(t, f.db.sql.QueryRow("SELECT phase FROM operations WHERE id=?", id).Scan(&phase))
	require.Equal(t, "receive", phase)
	require.Zero(t, f.host.calls["checkout"])
}

func TestRetryPreparedTree(t *testing.T) {
	for _, step := range []string{"verify", "activate"} {
		t.Run(step, func(t *testing.T) {
			ctx, f := t.Context(), fixture(t)
			id := f.running(t)
			sha := strings.Repeat("a", 40)
			f.host.exits[step] = []int{1, 0}
			require.Error(t, f.prepare(t, id, sha))
			b, err := f.s.Inspect(ctx, id)
			require.NoError(t, err)
			require.Equal(t, step, b.Workspace.Phase)
			require.Empty(t, b.Workspace.ActiveSHA)
			f.reopen(t)
			require.NoError(t, f.s.Recover(ctx))
			b, err = f.s.Retry(ctx, id)
			require.NoError(t, err)
			require.Equal(t, WorkspaceReady, b.Workspace.State)
			require.Equal(t, sha, b.Workspace.ActiveSHA)
			require.Equal(t, 1, f.host.calls["post-checkout"])
			require.Equal(t, 1, f.host.calls["checkout"])
			require.Equal(t, 2, f.host.calls["verify"])
			require.Equal(t, 1, f.host.calls["post-init"])
		})
	}
}

func TestRetryPrunedTree(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	sha := strings.Repeat("a", 40)
	f.host.exits["activate"] = []int{1, 0}
	require.Error(t, f.prepare(t, id, sha))
	require.NoError(t, f.s.Stop(ctx, id))
	require.NoError(t, f.s.Start(ctx, id))
	f.host.exits["check-tree"] = []int{44}
	b, err := f.s.Retry(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, b.Workspace.State)
	require.Equal(t, 2, f.host.calls["post-checkout"])
	require.Equal(t, 2, f.host.calls["checkout"])
}

func TestRetryTreeProbeFailure(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.exits["activate"] = []int{1, 0}
	require.Error(t, f.prepare(t, id, strings.Repeat("a", 40)))
	f.host.exits["check-tree"] = []int{2, 0}
	b, err := f.s.Retry(ctx, id)
	require.Error(t, err)
	require.Equal(t, "activate", b.Workspace.Phase)
	require.Contains(t, b.Workspace.Error, "check-tree")
	b, err = f.s.Retry(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, b.Workspace.State)
	require.Equal(t, 1, f.host.calls["post-checkout"])
}

func TestRetryBeforePendingTreeMigration(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.exits["verify"] = []int{1, 0}
	require.Error(t, f.prepare(t, id, strings.Repeat("a", 40)))
	_, err := f.db.sql.Exec("ALTER TABLE workspace DROP COLUMN pending_tree")
	require.NoError(t, err)
	f.reopen(t)
	b, err := f.s.Retry(ctx, id)
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, b.Workspace.State)
	require.Equal(t, 2, f.host.calls["checkout"])
}

// Exercise the actual shell checks against a private guest directory.
func TestWorkspacePathChecks(t *testing.T) {
	for _, name := range []string{"post-init", "check-tree"} {
		t.Run(name, func(t *testing.T) {
			ctx, f := t.Context(), fixture(t)
			id := f.running(t)
			sha := strings.Repeat("a", 40)
			root := t.TempDir()
			if name == "post-init" {
				require.NoError(t, os.WriteFile(root+"/post-init", []byte("#!/bin/sh\nexit 0\n"), 0644))
			} else {
				f.host.exits["activate"] = []int{1}
				require.Error(t, f.prepare(t, id, sha))
				require.NoError(t, os.Symlink("loop", root+"/loop"))
			}
			f.host.run = func(ctx context.Context, p Process) (Handle, error) {
				if p.Argv[3] != name {
					return fakeHandle{wait: func() (int, error) { return 0, nil }}, nil
				}
				p.Argv[2] = strings.ReplaceAll(p.Argv[2], "/etc/snx/hooks", root)
				if name == "check-tree" {
					p.Argv[4] = root + "/loop/tree"
				}
				cmd := exec.CommandContext(ctx, p.Argv[0], p.Argv[1:]...)
				cmd.Stderr = p.Stderr
				return fakeHandle{wait: func() (int, error) {
					err := cmd.Run()
					var exit *exec.ExitError
					if errors.As(err, &exit) {
						return exit.ExitCode(), nil
					}
					return 0, err
				}}, nil
			}
			if name == "post-init" {
				require.ErrorContains(t, f.prepare(t, id, sha), "not executable")
				require.NoError(t, os.Chmod(root+"/post-init", 0755))
			} else {
				b, err := f.s.Retry(ctx, id)
				require.Error(t, err)
				require.Equal(t, "activate", b.Workspace.Phase)
				require.NoError(t, os.Remove(root+"/loop"))
				require.NoError(t, os.Mkdir(root+"/loop", 0755))
			}
			b, err := f.s.Retry(ctx, id)
			require.NoError(t, err)
			require.Equal(t, WorkspaceReady, b.Workspace.State)
		})
	}
}

func TestGitHookPublications(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id, other := f.running(t), f.running(t)
	publish := PublishInput{Name: "game", Port: 27015, Protocol: "udp"}
	_, err := f.s.Publish(ctx, other, publish)
	require.NoError(t, err)
	game, err := f.s.Publish(ctx, id, publish)
	require.NoError(t, err)
	var deliveries []string
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		if p.Argv[3] == "post-checkout" {
			deliveries = append(deliveries, p.Env["SNX_PORTS_JSON"])
		}
		return fakeHandle{wait: func() (int, error) { return 0, nil }}, nil
	}
	require.NoError(t, f.prepare(t, id, strings.Repeat("a", 40)))
	require.NoError(t, f.s.Unpublish(ctx, id, game.ID))
	require.NoError(t, f.prepare(t, id, strings.Repeat("b", 40)))
	require.Len(t, deliveries, 2)
	var ports []Port
	require.NoError(t, json.Unmarshal([]byte(deliveries[0]), &ports))
	require.Equal(t, []Port{game}, ports)
	require.Equal(t, "[]", deliveries[1])
}
