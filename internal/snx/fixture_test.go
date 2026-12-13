package snx

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testFixture struct {
	s    *Service
	host *fakeHost
	db   *Store
	now  time.Time
}

func fixture(t *testing.T) *testFixture {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "snx.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	f := &testFixture{db: db, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	db.now = func() time.Time { return f.now }
	f.host = &fakeHost{t: t, db: db, lost: make(chan struct{}),
		instances: map[string]Instance{},
		images:    []Image{{Aliases: []string{"ubuntu-base"}, Fingerprint: strings.Repeat("a", 64)}},
		info:      Info{CPU: 8, Capacity: Capacity{64 * gib, 64 * gib, 512 * gib, 512 * gib, 512 * gib, 4 * gib, 30 * gib}},
	}
	f.s = NewWithContext(t.Context(), db, f.host, DefaultConfig(), db.now)
	return f
}

type fakeHost struct {
	t                             *testing.T
	db                            *Store
	lost                          chan struct{}
	run                           func(context.Context, Process) (Handle, error)
	observe                       func(context.Context, string) (Handle, error)
	driftRAM                      string
	mu                            sync.Mutex
	instances                     map[string]Instance
	info                          Info
	images                        []Image
	probeErr, destroyErr, stopErr error
}

func (h *fakeHost) Inventory(context.Context) (Info, []Image, error) { return h.info, h.images, nil }

func (h *fakeHost) Provision(ctx context.Context, b Sandbox) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.instances[b.ID] = Instance{ID: b.ID, Name: b.ID, Managed: true, State: Running}
	return nil
}

func (h *fakeHost) Power(ctx context.Context, b Sandbox, on bool) error {
	id := b.ID
	h.mu.Lock()
	defer h.mu.Unlock()
	i, ok := h.instances[id]
	if !ok {
		return ErrNotFound
	}
	if on {
		if h.driftRAM != "" && b.RAM != h.driftRAM {
			return errors.New("memory mismatch")
		}
		i.State = Running
	} else {
		if h.stopErr != nil {
			return h.stopErr
		}
		i.State = Stopped
	}
	h.instances[id] = i
	return nil
}

func (h *fakeHost) Probe(context.Context, string) error { return h.probeErr }

func (h *fakeHost) Instances(context.Context) ([]Instance, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Instance
	for _, i := range h.instances {
		out = append(out, i)
	}
	return out, nil
}

func (h *fakeHost) Destroy(ctx context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.destroyErr != nil {
		return h.destroyErr
	}
	delete(h.instances, id)
	return nil
}

func (f *testFixture) running(t *testing.T) string {
	t.Helper()
	b, err := f.s.Create(t.Context(), CreateInput{Template: "ubuntu-base"})
	require.NoError(t, err)
	return b.ID
}

type fakeHandle struct{ wait func() (int, error) }

func (fakeHandle) ID() string           { return "op-1" }
func (h fakeHandle) Wait() (int, error) { return h.wait() }

func (h *fakeHost) Run(ctx context.Context, id string, p Process) (Handle, error) {
	if h.run != nil {
		return h.run(ctx, p)
	}
	return fakeHandle{wait: func() (int, error) {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-h.lost:
			return 0, errors.New("lost observer")
		}
	}}, nil
}

func (h *fakeHost) Observe(ctx context.Context, id, op string) (Handle, error) {
	if h.observe != nil {
		return h.observe(ctx, op)
	}
	return nil, ErrNotFound
}

func (h *fakeHost) lose() {
	close(h.lost)
	require.Eventually(h.t, func() bool {
		var n int
		return h.db.sql.QueryRow("SELECT count(*) FROM executions WHERE state='interrupted'").Scan(&n) == nil && n > 0
	}, 3*time.Second, time.Millisecond)
}
