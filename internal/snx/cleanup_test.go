package snx

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestExpiredRestart(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id := f.running(t)
	f.host.instances["foreign"] = Instance{Name: "foreign", State: Running}
	f.advance(time.Hour)
	b, err := f.s.SetTTL(ctx, id, "1h")
	require.NoError(t, err)
	require.Equal(t, f.now.Add(time.Hour), *b.ExpiresAt)
	require.NoError(t, f.s.Stop(ctx, id))
	f.advance(time.Hour)
	f.reopen(t)
	f.host.destroyErr = errors.New("busy")
	require.ErrorIs(t, f.s.Recover(ctx), f.host.destroyErr)
	b, err = f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Deleting, b.State)
	require.Contains(t, b.Error, "busy")
	f.host.destroyErr = nil
	require.NoError(t, f.s.Sweep(ctx))
	require.NoError(t, f.s.Remove(ctx, id))
	require.Contains(t, f.host.instances, "foreign")
	_, err = f.s.Inspect(ctx, id)
	require.ErrorIs(t, err, ErrNotFound)
	var retired string
	require.NoError(t, f.db.sql.QueryRow("SELECT id FROM retired_ids WHERE id=?", id).Scan(&retired))
}

func TestExpiryGate(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id := f.running(t)
	f.advance(24 * time.Hour)
	_, err := f.s.Exec(ctx, id, Command{Command: "true"})
	require.ErrorIs(t, err, ErrExpired)
	_, err = f.s.SetTTL(ctx, id, "0")
	require.ErrorIs(t, err, ErrExpired)
	require.ErrorIs(t, f.s.Start(ctx, id), ErrExpired)
	require.ErrorIs(t, f.s.Stop(ctx, id), ErrExpired)
}

func TestNoExpiry(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id := f.running(t)
	_, err := f.s.SetTTL(ctx, id, "-1s")
	require.Error(t, err)
	b, err := f.s.SetTTL(ctx, id, "0")
	require.NoError(t, err)
	require.Nil(t, b.ExpiresAt)
	require.Equal(t, "0", b.TTL)
	f.advance(48 * time.Hour)
	require.NoError(t, f.s.Sweep(ctx))
	require.Contains(t, f.host.instances, id)
}

func TestRecoverOwnershipAndIsolation(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	foreign, renamed, partial, missing, expired := f.running(t), f.running(t), f.running(t), f.running(t), f.running(t)
	f.host.instances[foreign] = Instance{Name: foreign, ID: foreign, State: Running}
	f.host.instances[renamed] = Instance{Name: "renamed", ID: renamed, Managed: true, State: Running}
	delete(f.host.instances, missing)
	require.NoError(t, f.s.transition(ctx, partial, Running, Creating, ""))
	_, err := f.s.SetTTL(ctx, expired, "1h")
	require.NoError(t, err)
	f.advance(time.Hour)
	f.reopen(t)
	require.Error(t, f.s.Recover(ctx))
	for _, id := range []string{partial, expired} {
		require.NotContains(t, f.host.instances, id)
		_, err := f.s.Inspect(ctx, id)
		require.ErrorIs(t, err, ErrNotFound)
	}
	for _, id := range []string{foreign, renamed, missing} {
		b, err := f.s.Inspect(ctx, id)
		require.NoError(t, err)
		require.Equal(t, Failed, b.State)
		require.NotEmpty(t, b.Error)
	}
	for _, id := range []string{foreign, renamed} {
		require.Error(t, f.s.Remove(ctx, id))
		require.Equal(t, Running, f.host.instances[id].State)
	}
	require.Error(t, f.s.Sweep(ctx))
}

func TestRecoverPowerAndCommands(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	starting, stopping, running := f.running(t), f.running(t), f.running(t)
	port, err := f.s.Publish(ctx, starting, PublishInput{Port: 80, Protocol: "tcp"})
	require.NoError(t, err)
	require.NoError(t, f.s.Stop(ctx, starting))
	require.NoError(t, f.db.Reserve(ctx, Reservation{ID: starting}, f.host.info.Capacity))
	require.NoError(t, f.host.Power(ctx, Sandbox{ID: starting}, true))
	for _, id := range []string{running, stopping} {
		e := Execution{ID: "exec-" + id, State: ExecutionRunning, StartedAt: f.now, Command: "test"}
		require.NoError(t, f.s.reserveOperation(ctx, id, "exec", e.ID, &e))
	}
	require.NoError(t, f.s.transition(ctx, stopping, Running, Stopping, ""))
	f.reopen(t)
	require.NoError(t, f.s.Recover(ctx))
	require.Contains(t, f.host.proxies[starting], port.ID)
	for id, state := range map[string]SandboxState{starting: Running, stopping: Stopped, running: Running} {
		b, err := f.s.Inspect(ctx, id)
		require.NoError(t, err)
		require.Equal(t, state, b.State)
		require.Equal(t, state, f.host.instances[id].State)
	}
	for _, id := range []string{running, stopping} {
		p, err := f.s.Execution(ctx, id, "exec-"+id, 0)
		require.NoError(t, err)
		require.Equal(t, ExecutionInterrupted, p.Execution.State)
	}
	_, _, err = f.s.claim(ctx, running, "receive")
	require.ErrorIs(t, err, ErrBusy)
	require.NoError(t, f.s.Start(ctx, stopping))
	_, release, err := f.s.claim(ctx, stopping, "receive")
	require.NoError(t, err)
	release()
}

func TestRemoveResourceAccounting(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	_, err := f.s.Publish(ctx, id, PublishInput{Port: 80, Protocol: "tcp"})
	require.NoError(t, err)
	f.host.stopErr = errors.New("stop failed")
	require.ErrorIs(t, f.s.Remove(ctx, id), f.host.stopErr)
	check := func(expected int64) {
		var ram, disk int64
		require.NoError(t, f.db.sql.QueryRow("SELECT reserved_ram,reserved_disk FROM sandboxes WHERE id=?", id).Scan(&ram, &disk))
		require.Equal(t, expected, ram)
		require.Equal(t, int64(32*gib), disk)
		ports, err := f.s.Ports(ctx, id)
		require.NoError(t, err)
		require.Len(t, ports, 1)
	}
	check(8 * gib)
	f.host.stopErr = nil
	f.host.proxyRemoveErr = errors.New("proxy failed")
	require.ErrorIs(t, f.s.Sweep(ctx), f.host.proxyRemoveErr)
	check(0)
	f.host.proxyRemoveErr = nil
	require.NoError(t, f.s.Sweep(ctx))
	require.NotContains(t, f.host.instances, id)
}

func TestRemoveDrains(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	_, release, err := f.s.claim(ctx, id, "receive")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- f.s.Remove(ctx, id) }()
	require.Eventually(t, func() bool { b, err := f.s.Inspect(ctx, id); return err == nil && b.State == Deleting }, time.Second, time.Millisecond)
	_, err = f.s.Exec(ctx, id, Command{Command: "true"})
	require.ErrorIs(t, err, ErrBusy)
	f.running(t)
	release()
	require.NoError(t, <-done)
	require.NotContains(t, f.host.instances, id)
}

func TestRecoverUnconfirmedPower(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.instances[id] = Instance{Name: id, ID: id, Managed: true, State: "unknown"}
	require.Error(t, f.s.Recover(ctx))
	require.Error(t, f.s.Remove(ctx, id))
	require.Contains(t, f.host.instances, id)
}

func TestRecoverFailedStart(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	require.NoError(t, f.s.transition(ctx, id, Running, Starting, ""))
	f.host.probeErr = errors.New("not ready")
	require.ErrorIs(t, f.s.Recover(ctx), f.host.probeErr)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stopped, b.State)
	require.Equal(t, Stopped, f.host.instances[id].State)
	require.Contains(t, b.Error, "not ready")
}

func TestRemoveForcedStopPartial(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	e := Execution{ID: "orphan", State: ExecutionRunning, StartedAt: f.now, Command: "test"}
	require.NoError(t, f.s.reserveOperation(ctx, id, "exec", e.ID, &e))
	// Simulate shutdown during the command's grace period.
	daemon, cancel := context.WithCancel(ctx)
	f.s.daemon = daemon
	cancel()
	f.host.destroyErr = errors.New("destroy failed")
	require.ErrorIs(t, f.s.Remove(ctx, id), f.host.destroyErr)
	p, err := f.s.Execution(ctx, id, e.ID, 0)
	require.NoError(t, err)
	require.Equal(t, ExecutionInterrupted, p.Execution.State)
	require.Nil(t, p.Execution.ExitCode)
	f.host.destroyErr = nil
	require.NoError(t, f.s.Sweep(ctx))
	_, err = f.s.Execution(ctx, id, e.ID, 0)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestRecoverUnexpectedRunning(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	require.NoError(t, f.s.Stop(ctx, id))
	require.NoError(t, f.host.Power(ctx, Sandbox{ID: id}, true))
	f.host.stopErr = errors.New("still running")
	require.ErrorIs(t, f.s.Recover(ctx), f.host.stopErr)
	var ram int64
	require.NoError(t, f.db.sql.QueryRow("SELECT reserved_ram FROM sandboxes WHERE id=?", id).Scan(&ram))
	require.Equal(t, int64(8*gib), ram)
}

func TestExpiredGraceDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, f := t.Context(), fixture(t)
		id := f.running(t)
		_, _, err := f.s.claim(ctx, id, "receive")
		require.NoError(t, err)
		f.advance(24 * time.Hour)
		start := time.Now()
		require.NoError(t, f.s.Sweep(ctx))
		require.Equal(t, 10*time.Second, time.Since(start))
		require.NotContains(t, f.host.instances, id)
	})
}
