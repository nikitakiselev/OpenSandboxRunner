package snx

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	b, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base"})
	require.NoError(t, err)
	require.Regexp(t, "^sbx-[0-9a-f]{32}$", b.ID)
	require.Equal(t, b.ID, b.Name)
	require.Equal(t, strings.Repeat("a", 64), b.Fingerprint)
	require.Equal(t, Running, b.State)
	require.Equal(t, WorkspaceEmpty, b.Workspace.State)
	require.Equal(t, f.now.Add(24*time.Hour), *b.ExpiresAt)
	require.NoError(t, f.s.Stop(ctx, b.ID))
	f.host.images = nil
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.s.Start(ctx, b.ID))
	got, err := f.s.Inspect(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, b, got)
	info, err := f.s.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, info.Count)
}

func TestRollback(t *testing.T) {
	f := fixture(t)
	f.host.probeErr = errors.New("exec unavailable")
	_, err := f.s.Create(t.Context(), CreateInput{Template: "ubuntu-base"})
	require.ErrorIs(t, err, f.host.probeErr)
	require.Empty(t, f.host.instances)
	items, err := f.s.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestRollbackPending(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	f.host.probeErr = errors.New("exec unavailable")
	f.host.destroyErr = errors.New("busy")
	_, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base"})
	require.ErrorIs(t, err, f.host.destroyErr)
	items, err := f.s.List(ctx)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, Deleting, items[0].State)
}

func TestStartRollback(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	b, err := f.s.Create(ctx, CreateInput{Template: strings.Repeat("a", 64), TTL: new("0")})
	require.NoError(t, err)
	require.Nil(t, b.ExpiresAt)
	require.NoError(t, f.s.Stop(ctx, b.ID))
	f.host.probeErr = errors.New("exec unavailable")
	require.ErrorIs(t, f.s.Start(ctx, b.ID), f.host.probeErr)
	got, err := f.s.Inspect(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, Stopped, got.State)
	f.host.stopErr = errors.New("still running")
	require.ErrorIs(t, f.s.Start(ctx, b.ID), f.host.stopErr)
	var ram int64
	require.NoError(t, f.db.sql.QueryRow("SELECT reserved_ram FROM sandboxes WHERE id=?", b.ID).Scan(&ram))
	require.Equal(t, int64(8*gib), ram)
}

func TestLifecycleInvalid(t *testing.T) {
	f := fixture(t)
	for _, in := range []CreateInput{
		{Template: "absent"},
		{Template: "ubuntu-base", CPU: new(int64(0))},
		{Template: "ubuntu-base", CPU: new(int64(9))},
		{Template: "ubuntu-base", GPU: new(true)},
		{Template: "ubuntu-base", Disk: new("0")},
		{Template: "ubuntu-base", TTL: new("-1h")},
	} {
		_, err := f.s.Create(t.Context(), in)
		require.Error(t, err)
	}
}

func TestLifecycleFingerprintPrecedesAlias(t *testing.T) {
	f := fixture(t)
	fp := strings.Repeat("a", 64)
	f.host.images = append([]Image{{Aliases: []string{fp}, Fingerprint: strings.Repeat("b", 64)}}, f.host.images...)
	b, err := f.s.Create(t.Context(), CreateInput{Template: fp})
	require.NoError(t, err)
	require.Equal(t, fp, b.Fingerprint)
}

func TestStartUsesStoredLimits(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	b, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base", RAM: new("6GiB")})
	require.NoError(t, err)
	require.NoError(t, f.s.Stop(ctx, b.ID))
	f.s.cfg.Defaults.RAM = "16GiB"
	f.host.driftRAM = "16GiB"
	require.Error(t, f.s.Start(ctx, b.ID))
	after, err := f.s.Inspect(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, Stopped, after.State)
	f.host.driftRAM = "6GiB"
	require.NoError(t, f.s.Start(ctx, b.ID))
	got, err := f.s.Inspect(ctx, b.ID)
	require.NoError(t, err)
	require.Equal(t, "6GiB", got.RAM)
}
