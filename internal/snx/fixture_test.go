package snx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testFixture struct {
	path string
	s    *Service
	host *fakeHost
	db   *Store
	now  time.Time
}

func fixture(t *testing.T) *testFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snx.db")
	db, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	f := &testFixture{path: path, db: db, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	db.now = func() time.Time { return f.now }
	f.host = &fakeHost{t: t, db: db, lost: make(chan struct{}),
		refs: map[string]string{}, active: map[string]string{},
		instances: map[string]Instance{}, exits: map[string][]int{}, calls: map[string]int{},
		occupied: map[string]bool{},
		proxies:  map[string]map[string]Port{},
		images:   []Image{{Aliases: []string{"ubuntu-base"}, Fingerprint: strings.Repeat("a", 64)}},
		info:     Info{CPU: 8, Capacity: Capacity{64 * gib, 64 * gib, 512 * gib, 512 * gib, 512 * gib, 4 * gib, 30 * gib}},
	}
	cfg := DefaultConfig()
	cfg.Listen = "192.168.88.68:8080"
	f.s = NewWithContext(t.Context(), db, f.host, cfg, db.now)
	return f
}

type fakeHost struct {
	guestDir                      string
	fileRoots                     map[string]*os.Root
	refs, active                  map[string]string
	exits                         map[string][]int
	calls                         map[string]int
	pruneErr                      error
	t                             *testing.T
	db                            *Store
	lost                          chan struct{}
	run                           func(context.Context, Process) (Handle, error)
	observe                       func(context.Context, string) (Handle, error)
	driftRAM                      string
	mu                            sync.Mutex
	instances                     map[string]Instance
	occupied                      map[string]bool
	proxies                       map[string]map[string]Port
	info                          Info
	images                        []Image
	probeErr, destroyErr, stopErr error
	proxyAddErr, proxyRemoveErr   error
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
		if i.State != Running && len(h.proxies[id]) > 0 {
			return errors.New("unexpected expanded instance devices")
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

func (h *fakeHost) PruneTrees(ctx context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.instances[id].State != Stopped {
		return errors.New("instance still running")
	}
	h.calls["prune"]++
	return h.pruneErr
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
	delete(h.proxies, id)
	return nil
}

func (f *testFixture) running(t *testing.T) string {
	t.Helper()
	b, err := f.s.Create(t.Context(), CreateInput{Template: "ubuntu-base"})
	require.NoError(t, err)
	return b.ID
}

func (h *fakeHost) Proxy(ctx context.Context, id string, p Port, add bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !add {
		if h.proxyRemoveErr != nil {
			return h.proxyRemoveErr
		}
		delete(h.proxies[id], p.ID)
		return nil
	}
	if h.instances[id].State != Running {
		return errors.New("instance is stopped")
	}
	key := fmt.Sprintf("%s:%d", p.Protocol, p.HostPort)
	if h.occupied[key] {
		return ErrPortBusy
	}
	for sandbox, ports := range h.proxies {
		if h.instances[sandbox].State != Running {
			continue
		}
		for _, other := range ports {
			if other.ID != p.ID && other.Host == p.Host && other.HostPort == p.HostPort && other.Protocol == p.Protocol {
				return ErrPortBusy
			}
		}
	}
	if h.proxies[id] == nil {
		h.proxies[id] = map[string]Port{}
	}
	h.proxies[id][p.ID] = p
	return h.proxyAddErr
}

type fakeHandle struct{ wait func() (int, error) }

func (fakeHandle) ID() string           { return "op-1" }
func (h fakeHandle) Wait() (int, error) { return h.wait() }

func (h *fakeHost) Run(ctx context.Context, id string, p Process) (Handle, error) {
	if h.run != nil {
		return h.run(ctx, p)
	}
	if len(p.Argv) >= 4 && p.Argv[1] == "-ec" {
		h.mu.Lock()
		defer h.mu.Unlock()
		name := p.Argv[3]
		h.calls[name]++
		code := 0
		if exits := h.exits[name]; len(exits) > 0 {
			code, h.exits[name] = exits[0], exits[1:]
		}
		if code == 0 {
			switch name {
			case "head":
				fmt.Fprintln(p.Stdout, h.refs[id])
			case "active":
				fmt.Fprintln(p.Stdout, h.active[id])
			case "activate":
				h.active[id] = p.Argv[4]
			}
		}
		return fakeHandle{wait: func() (int, error) { return code, nil }}, nil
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

func (f *testFixture) advance(d time.Duration) { f.now = f.now.Add(d) }

func (f *testFixture) reopen(t *testing.T) {
	t.Helper()
	require.NoError(t, f.db.Close())
	db, err := Open(f.path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	db.now = f.db.now
	f.db, f.host.db = db, db
	f.s = NewWithContext(t.Context(), db, f.host, f.s.cfg, db.now)
}

func (h *fakeHost) InstallFileHelper(ctx context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fileRoots == nil {
		h.fileRoots = map[string]*os.Root{}
	}
	if h.fileRoots[id] != nil {
		return nil
	}
	dir := h.guestDir
	if dir == "" {
		dir = h.t.TempDir()
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	h.t.Cleanup(func() { root.Close() })
	h.fileRoots[id] = root
	return root.Mkdir("tmp", 0755)
}

func (h *fakeHost) fileRoot(id string) *os.Root {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fileRoots[id]
}

func (h *fakeHost) Upload(id, p string, src io.Reader) error {
	return writeFile(h.fileRoot(id), p, src)
}

func (h *fakeHost) Download(id, p string, dst io.Writer) error {
	root := h.fileRoot(id)
	// Git scripts in gitFixture substitute the host temporary directory.
	if h.guestDir != "" && strings.HasPrefix(p, "/workspace/") {
		link, err := root.Readlink("workspace")
		if err != nil {
			return err
		}
		p = strings.TrimPrefix(link, h.guestDir) + strings.TrimPrefix(p, "/workspace")
	}
	return readFile(root, p, dst)
}
