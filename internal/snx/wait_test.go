package snx

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWait(t *testing.T) {
	f := fixture(t)
	id := f.running(t)
	sha := strings.Repeat("a", 40)
	ctx := t.Context()
	wait := func(target, timeout string) (Sandbox, error) {
		return f.s.Wait(ctx, id, target, timeout)
	}
	box, err := wait("", "200ms")
	require.NoError(t, err)
	require.Equal(t, WorkspaceEmpty, box.Workspace.State)

	require.NoError(t, f.s.transition(ctx, id, Running, Starting, ""))
	done := make(chan error, 1)
	time.AfterFunc(50*time.Millisecond, func() {
		done <- f.s.transition(ctx, id, Starting, Running, "")
	})
	box, err = wait("", "3s")
	require.NoError(t, err)
	require.Equal(t, Running, box.State)
	require.NoError(t, <-done)

	require.NoError(t, f.prepare(t, id, sha))
	box, err = wait(sha, "200ms")
	require.NoError(t, err)
	require.Equal(t, sha, box.Workspace.ActiveSHA)
	_, err = wait(strings.Repeat("b", 40), "50ms")
	require.Equal(t, "timeout", apiFault(id, err).Code)

	_, err = f.db.sql.Exec("UPDATE workspace SET state='initializing', phase='post-init' WHERE id=?", id)
	require.NoError(t, err)
	for _, target := range []string{"", sha} {
		_, err = wait(target, "50ms")
		require.Equal(t, "timeout", apiFault(id, err).Code)
	}
	time.AfterFunc(50*time.Millisecond, func() {
		_, err := f.db.sql.Exec("UPDATE workspace SET state='ready', phase='' WHERE id=?", id)
		done <- err
	})
	box, err = wait(sha, "3s")
	require.NoError(t, err)
	require.Equal(t, WorkspaceReady, box.Workspace.State)
	require.Equal(t, sha, box.Workspace.ActiveSHA)
	require.NoError(t, <-done)
}

func TestWaitFailure(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	sha := strings.Repeat("a", 40)
	_, err := f.s.Wait(ctx, "missing", "", "1s")
	require.ErrorIs(t, err, ErrNotFound)
	before, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	client, cancel := context.WithCancel(ctx)
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = f.s.Wait(client, id, sha, "1s")
	require.ErrorIs(t, err, context.Canceled)
	after, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, before.Workspace, after.Workspace)

	for _, state := range []SandboxState{Stopping, Stopped, Deleting, Failed} {
		require.NoError(t, f.s.transition(ctx, id, Running, state, ""))
		_, err = f.s.Wait(ctx, id, "", "1s")
		require.Equal(t, "conflict", apiFault(id, err).Code)
		require.NoError(t, f.s.transition(ctx, id, state, Running, ""))
	}
	f.host.exits["post-init"] = []int{17}
	require.Error(t, f.prepare(t, id, sha))
	_, err = f.s.Wait(ctx, id, sha, "1s")
	require.Equal(t, "conflict", apiFault(id, err).Code)
	f.host.exits["post-create"] = []int{17}
	box, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base"})
	require.NoError(t, err)
	_, err = f.s.Wait(ctx, box.ID, "", "1s")
	require.Equal(t, "conflict", apiFault(box.ID, err).Code)
}
