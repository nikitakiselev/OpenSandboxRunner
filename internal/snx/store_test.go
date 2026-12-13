package snx

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const gib = 1 << 30

func testCapacity() Capacity {
	return Capacity{12 * gib, 12 * gib, 126 * gib, 126 * gib, 126 * gib, 4 * gib, 30 * gib}
}

func testReservation(id string) Reservation {
	return Reservation{ID: id, Name: id, CPU: 4, RAM: 8 * gib, Disk: 32 * gib}
}

func TestReserveLast(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	reserve := func(id string) error { return f.db.Reserve(ctx, testReservation(id), testCapacity()) }
	require.NoError(t, reserve("a"))
	require.NoError(t, f.db.Stopped("a"))
	ch := make(chan error, 2)
	for _, id := range []string{"a", "b"} {
		go func() { ch <- reserve(id) }()
	}
	a, b := <-ch, <-ch
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, ErrResources)
}

func TestStoppedDisk(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	c := testCapacity()
	c.PoolTotal = 94 * gib
	reserve := func(id string) error { return f.db.Reserve(ctx, testReservation(id), c) }
	require.NoError(t, reserve("a"))
	require.NoError(t, f.db.Stopped("a"))
	c.PoolFree = 61 * gib
	require.ErrorIs(t, reserve("b"), ErrResources)
	require.NoError(t, reserve("a"))
	require.NoError(t, f.db.Stopped("a"))

	// With enough physical space, the remaining quota is the limiting factor.
	c.PoolFree = 93 * gib
	c.PoolTotal = 93 * gib
	require.ErrorIs(t, reserve("b"), ErrResources)
	c.PoolTotal = 94 * gib
	require.NoError(t, reserve("b"))
}

func TestPhysicalFree(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	c := testCapacity()
	c.RAMFree = 11 * gib
	reserve := func(id string) error { return f.db.Reserve(ctx, testReservation(id), c) }
	err := reserve("a")
	require.ErrorIs(t, err, ErrResources)
	var fault *Fault
	require.ErrorAs(t, err, &fault)
	require.Equal(t, "insufficient_resources", fault.Code)
	require.Equal(t, map[string]int64{"ram": 8 * gib, "disk": 32 * gib}, fault.Details["requested"])
	require.Equal(t, map[string]int64{"ram": 7 * gib, "disk": 96 * gib}, fault.Details["available"])
	c.RAMFree = 12 * gib
	c.HostFree = 61 * gib
	require.ErrorIs(t, reserve("a"), ErrResources)
	c.HostFree = 62 * gib
	c.PoolFree = 61 * gib
	require.ErrorIs(t, reserve("a"), ErrResources)
	c.PoolFree = 62 * gib
	require.NoError(t, reserve("a"))
}

func TestReserveRestartUsesStoredLimits(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	c := testCapacity()
	r := testReservation("a")
	require.NoError(t, f.db.Reserve(ctx, r, c))
	require.ErrorIs(t, f.db.Reserve(ctx, r, c), ErrBusy)
	require.NoError(t, f.db.Stopped("a"))
	c.RAMFree = 11 * gib
	require.ErrorIs(t, f.db.Reserve(ctx, Reservation{ID: "a"}, c), ErrResources)
	c.RAMFree = 12 * gib
	c.HostFree = 0
	require.NoError(t, f.db.Reserve(ctx, Reservation{ID: "a"}, c))
	var state string
	var cpu, ram, disk int64
	require.NoError(t, f.db.sql.QueryRow("SELECT state,reserved_cpu,reserved_ram,reserved_disk FROM sandboxes WHERE id='a'").Scan(&state, &cpu, &ram, &disk))
	require.Equal(t, "starting", state)
	require.Equal(t, r.CPU, cpu)
	require.Equal(t, r.RAM, ram)
	require.Equal(t, r.Disk, disk)
}
