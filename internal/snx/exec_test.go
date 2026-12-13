package snx

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLostObserver(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	e, err := f.s.Exec(ctx, id, Command{Command: "sleep 30"})
	require.NoError(t, err)
	f.host.lose()
	p, err := f.s.Execution(ctx, id, e.ID, 0)
	require.NoError(t, err)
	require.Equal(t, ExecutionInterrupted, p.Execution.State)
	_, _, err = f.s.claim(ctx, id, "receive")
	require.ErrorIs(t, err, ErrBusy)
	require.NoError(t, f.s.Stop(ctx, id))
	require.NoError(t, f.s.Start(ctx, id))
	_, release, err := f.s.claim(ctx, id, "receive")
	require.NoError(t, err)
	release()
}

func TestLateResult(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	var waits atomic.Int32
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		require.Equal(t, []string{"/bin/sh", "-c", "exit 17"}, p.Argv)
		require.Equal(t, "/workspace", p.Dir)
		require.Empty(t, p.Env)
		return fakeHandle{wait: func() (int, error) {
			waits.Add(1)
			_, err := p.Stdout.Write([]byte(strings.Repeat("x", 2<<20)))
			return 17, err
		}}, nil
	}
	request, cancel := context.WithCancel(ctx)
	e, err := f.s.Exec(request, id, Command{Command: "exit 17"})
	cancel()
	require.NoError(t, err)
	watch, err := f.s.Watch(ctx, id, e.ID)
	require.NoError(t, err)
	var events []Event
	for event := range watch {
		events = append(events, event)
	}
	require.Equal(t, "id", events[0].Type)
	require.Equal(t, "exit", events[len(events)-1].Type)
	p, err := f.s.Execution(ctx, id, e.ID, 0)
	require.NoError(t, err)
	require.True(t, p.Truncated)
	require.Equal(t, 17, *p.Execution.ExitCode)
	require.Positive(t, p.NextCursor)
	n := 0
	for _, c := range p.Chunks {
		n += len(c.Data)
	}
	require.Equal(t, 1<<20, n)
	require.EqualValues(t, 1, waits.Load())
}

func TestClaim(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	_, release, err := f.s.claim(ctx, id, "prepare")
	require.NoError(t, err)
	release()
	_, next, err := f.s.claim(ctx, id, "receive")
	require.NoError(t, err)
	release()
	_, _, err = f.s.claim(ctx, id, "upload")
	require.ErrorIs(t, err, ErrBusy)
	next()
	f.now = f.now.Add(24 * time.Hour)
	_, err = f.s.Exec(ctx, id, Command{Command: "true"})
	require.ErrorIs(t, err, ErrExpired)
}

func TestLaunchFailure(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.run = func(context.Context, Process) (Handle, error) { return nil, errors.New("launch failed") }
	e, err := f.s.Exec(ctx, id, Command{Command: "echo ok"})
	require.NoError(t, err)
	require.Equal(t, ExecutionFailed, e.State)
	_, release, err := f.s.claim(ctx, id, "receive")
	require.NoError(t, err)
	release()
}

func TestRecoverExec(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	e := Execution{ID: "recovered", State: ExecutionRunning, StartedAt: f.now, Command: "test"}
	require.NoError(t, f.s.reserveOperation(ctx, id, "exec", e.ID, &e))
	require.NoError(t, f.s.recordHandle(ctx, e.ID, "op-1"))
	f.host.run = func(context.Context, Process) (Handle, error) { t.Fatal("command replay"); return nil, nil }
	ready := make(chan struct{})
	f.host.observe = func(ctx context.Context, op string) (Handle, error) {
		require.Equal(t, "op-1", op)
		return fakeHandle{wait: func() (int, error) { <-ready; return 9, nil }}, nil
	}
	require.NoError(t, f.s.RecoverExec(ctx))
	_, _, err := f.s.claim(ctx, id, "receive")
	require.ErrorIs(t, err, ErrBusy)
	close(ready)
	require.Eventually(t, func() bool {
		p, err := f.s.Execution(ctx, id, e.ID, 0)
		return err == nil && p.Execution.ExitCode != nil && *p.Execution.ExitCode == 9
	}, 3*time.Second, time.Millisecond)
	_, release, err := f.s.claim(ctx, id, "receive")
	require.NoError(t, err)
	release()
}

func TestWatchConcurrent(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	ready := make(chan struct{})
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		_, err := p.Stdout.Write([]byte("first"))
		require.NoError(t, err)
		return fakeHandle{wait: func() (int, error) {
			<-ready
			_, err := p.Stderr.Write([]byte("last"))
			return 0, err
		}}, nil
	}
	e, err := f.s.Exec(ctx, id, Command{Command: "test"})
	require.NoError(t, err)
	slow, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err = f.s.Watch(slow, id, e.ID)
	require.NoError(t, err)
	stream, err := f.s.Watch(ctx, id, e.ID)
	require.NoError(t, err)
	close(ready)
	var events []Event
	for event := range stream {
		events = append(events, event)
	}
	require.Equal(t, []Event{
		{Type: "id", ID: e.ID, Cursor: 1},
		{Type: "stdout", Cursor: 6, Data: "first"},
		{Type: "stderr", Cursor: 10, Data: "last"},
		{Type: "exit", Cursor: 11, ExitCode: new(0), State: ExecutionCompleted},
	}, events)
	page, err := f.s.Execution(ctx, id, e.ID, 6)
	require.NoError(t, err)
	require.Equal(t, events[2:3], page.Chunks)
}

func TestUncertainLaunch(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.run = func(context.Context, Process) (Handle, error) { return nil, errExecUncertain }
	e, err := f.s.Exec(ctx, id, Command{Command: "test"})
	require.NoError(t, err)
	require.Equal(t, ExecutionInterrupted, e.State)
	_, _, err = f.s.claim(ctx, id, "receive")
	require.ErrorIs(t, err, ErrBusy)
}

func TestStopDrainsOutput(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	write := make(chan struct{})
	f.host.run = func(ctx context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-write:
			}
			_, err := p.Stderr.Write([]byte("buffered"))
			return 17, err
		}}, nil
	}
	e, err := f.s.Exec(ctx, id, Command{Command: "test"})
	require.NoError(t, err)
	events, err := f.s.Watch(ctx, id, e.ID)
	require.NoError(t, err)
	require.Equal(t, "id", (<-events).Type)
	stopped := make(chan error, 1)
	go func() { stopped <- f.s.Stop(ctx, id) }()
	require.Eventually(t, func() bool {
		f.host.mu.Lock()
		defer f.host.mu.Unlock()
		return f.host.instances[id].State == Stopped
	}, time.Second, time.Millisecond)
	select {
	case event := <-events:
		t.Fatalf("published before final write: %+v", event)
	case <-time.After(60 * time.Millisecond):
	}
	close(write)
	require.NoError(t, <-stopped)
	require.Equal(t, Event{Type: "stderr", Cursor: 9, Data: "buffered"}, <-events)
	require.Equal(t, Event{Type: "exit", Cursor: 10, ExitCode: new(17), State: ExecutionCompleted}, <-events)
	_, ok := <-events
	require.False(t, ok)
}

func TestLostStreamSealsJournal(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	var p Process
	f.host.run = func(_ context.Context, in Process) (Handle, error) {
		p = in
		return fakeHandle{wait: func() (int, error) { return 0, errors.New("connection lost") }}, nil
	}
	e, err := f.s.Exec(ctx, id, Command{Command: "test"})
	require.NoError(t, err)
	events, err := f.s.Watch(ctx, id, e.ID)
	require.NoError(t, err)
	require.Equal(t, "id", (<-events).Type)
	require.Equal(t, Event{Type: "exit", Cursor: 2, State: ExecutionInterrupted, Truncated: true}, <-events)
	_, err = p.Stdout.Write([]byte("late"))
	require.Error(t, err)
	page, err := f.s.Execution(ctx, id, e.ID, 0)
	require.NoError(t, err)
	require.Empty(t, page.Chunks)
	require.True(t, page.Truncated)
}

func TestRecoverObserverOnce(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	e := Execution{ID: "exec-orphan", State: ExecutionRunning, StartedAt: f.now, Command: "test"}
	require.NoError(t, f.s.reserveOperation(ctx, id, "exec", e.ID, &e))
	require.NoError(t, f.s.recordHandle(ctx, e.ID, "op-1"))
	ready := make(chan struct{})
	var observers atomic.Int32
	f.host.observe = func(ctx context.Context, op string) (Handle, error) {
		observers.Add(1)
		return fakeHandle{wait: func() (int, error) {
			select {
			case <-ready:
				return 9, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}}, nil
	}
	for range 2 {
		attempt, cancel := context.WithCancel(ctx)
		err := f.s.Recover(attempt)
		cancel()
		require.NoError(t, err)
	}
	close(ready)
	require.Eventually(t, func() bool {
		p, err := f.s.Execution(ctx, id, e.ID, 0)
		return err == nil && p.Execution.ExitCode != nil && *p.Execution.ExitCode == 9
	}, 3*time.Second, time.Millisecond)
	require.EqualValues(t, 1, observers.Load())
}

func TestUTF8Truncation(t *testing.T) {
	ctx, f := t.Context(), fixture(t)
	id := f.running(t)
	f.host.run = func(_ context.Context, p Process) (Handle, error) {
		return fakeHandle{wait: func() (int, error) {
			if _, err := io.WriteString(p.Stdout, "€"); err != nil {
				return 0, err
			}
			_, err := io.WriteString(p.Stdout, strings.Repeat("x", outputLimit-2))
			return 0, err
		}}, nil
	}
	page, err := f.s.execute(ctx, id, Command{Command: "test"}, nil)
	require.NoError(t, err)
	result := page.(Page)
	require.True(t, result.Truncated)
	require.EqualValues(t, outputLimit+2, result.NextCursor)
	var n int
	for _, chunk := range result.Chunks {
		require.NotEmpty(t, chunk.Data)
		require.Empty(t, strings.Trim(chunk.Data, "x"))
		n += len(chunk.Data)
	}
	require.Equal(t, outputLimit-2, n)
}
