package snx

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPortResume(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	a, b := f.running(t), f.running(t)
	in := PublishInput{Name: "web", Port: 8000, Protocol: "tcp", HostPort: 31000}
	p, err := f.s.Publish(ctx, a, in)
	require.NoError(t, err)
	require.Equal(t, "192.168.88.68", p.Host)
	require.Equal(t, PortActive, p.State)
	same, err := f.s.Publish(ctx, a, in)
	require.NoError(t, err)
	require.Equal(t, p.ID, same.ID)

	require.NoError(t, f.s.Stop(ctx, a))
	_, err = f.s.Publish(ctx, b, in)
	require.ErrorIs(t, err, ErrPortBusy)
	f.host.occupied["tcp:31000"] = true
	require.ErrorIs(t, f.s.Start(ctx, a), ErrPortBusy)
	ports, err := f.s.Ports(ctx, a)
	require.NoError(t, err)
	require.Len(t, ports, 1)
	require.Equal(t, 31000, ports[0].HostPort)
	require.Equal(t, PortReserved, ports[0].State)

	delete(f.host.occupied, "tcp:31000")
	require.NoError(t, f.s.Start(ctx, a))
	ports, err = f.s.Ports(ctx, a)
	require.NoError(t, err)
	require.Equal(t, []Port{p}, ports)
	require.NoError(t, f.s.Unpublish(ctx, a, p.ID))
	require.NoError(t, f.s.Unpublish(ctx, a, p.ID))
	_, err = f.s.Publish(ctx, b, in)
	require.NoError(t, err)
}

func TestPortRace(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	a, b := f.running(t), f.running(t)
	in := PublishInput{Name: "web", Port: 8000, Protocol: "tcp", HostPort: 31000}
	results := make(chan error, 2)
	for _, id := range []string{a, b} {
		go func() { _, err := f.s.Publish(ctx, id, in); results <- err }()
	}
	x, y := <-results, <-results
	if x != nil {
		x, y = y, x
	}
	require.NoError(t, x)
	require.ErrorIs(t, y, ErrPortBusy)

	udp := in
	udp.Protocol, udp.Name = "udp", "metrics"
	_, err := f.s.Publish(ctx, a, udp)
	require.NoError(t, err)
}

func TestPortImageAndDynamicRequest(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	f.host.occupied["tcp:31000"] = true
	f.host.images[0].Properties = map[string]string{
		"user.snx.port.web": "8000/tcp", "user.snx.port.metrics": "8125/udp", "description": "ignored",
	}
	in := PublishInput{Name: "web", Port: 8000, Protocol: "tcp"}
	b, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base", Publish: []PublishInput{in}})
	require.NoError(t, err)
	ports, err := f.s.Ports(ctx, b.ID)
	require.NoError(t, err)
	require.Len(t, ports, 2)
	p, err := f.s.Publish(ctx, b.ID, in)
	require.NoError(t, err)
	require.Equal(t, 31001, p.HostPort)
	require.Contains(t, ports, p)
	pinned := in
	pinned.HostPort = p.HostPort
	_, err = f.s.Publish(ctx, b.ID, pinned)
	require.Error(t, err)

	p, err = f.s.Publish(ctx, b.ID, PublishInput{Protocol: "tcp", Port: 8001})
	require.NoError(t, err)
	again, err := f.s.Publish(ctx, b.ID, PublishInput{Protocol: "tcp", Port: 8001})
	require.NoError(t, err)
	require.Equal(t, p.ID, again.ID)
}

func TestPortCreateRollback(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	f.host.occupied["tcp:31001"] = true
	first := PublishInput{Protocol: "tcp", Port: 8080, HostPort: 31000}
	second := PublishInput{Protocol: "tcp", Port: 8081, HostPort: 31001}
	_, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base", Publish: []PublishInput{first, second}})
	require.ErrorIs(t, err, ErrPortBusy)
	items, err := f.s.List(ctx)
	require.NoError(t, err)
	require.Empty(t, items)
	b, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base", Publish: []PublishInput{first}})
	require.NoError(t, err)
	ports, err := f.s.Ports(ctx, b.ID)
	require.NoError(t, err)
	require.Len(t, ports, 1)
	require.Equal(t, 31000, ports[0].HostPort)
}

func TestPortStartRollback(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id := f.running(t)
	for _, in := range []PublishInput{
		{Name: "first", Port: 8080, Protocol: "tcp", HostPort: 31000},
		{Name: "second", Port: 8081, Protocol: "tcp", HostPort: 31001},
	} {
		_, err := f.s.Publish(ctx, id, in)
		require.NoError(t, err)
	}
	require.NoError(t, f.s.Stop(ctx, id))
	f.host.occupied["tcp:31001"] = true
	require.ErrorIs(t, f.s.Start(ctx, id), ErrPortBusy)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stopped, b.State)
	ports, err := f.s.Ports(ctx, id)
	require.NoError(t, err)
	require.Len(t, ports, 2)
	for _, p := range ports {
		require.Equal(t, PortReserved, p.State)
	}
	require.Empty(t, f.host.proxies[id])
}

func TestPortValidation(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	a := f.running(t)
	for _, in := range []PublishInput{
		{Port: 0, Protocol: "tcp"}, {Port: 65536, Protocol: "tcp"},
		{Port: 1, Protocol: "sctp"}, {Port: 1, Protocol: "tcp", HostPort: 65536},
		{Port: 1, Protocol: "udp", HostPort: -1}, {Name: " ", Port: 1, Protocol: "tcp"},
	} {
		var bad *Fault
		_, err := f.s.Publish(ctx, a, in)
		require.ErrorAs(t, err, &bad)
		require.Equal(t, "invalid_request", bad.Code)
	}
	f.host.images[0].Properties = map[string]string{"user.snx.port.invalid": "abc/tcp"}
	_, err := f.s.Create(ctx, CreateInput{Template: "ubuntu-base"})
	require.Error(t, err)
	items, err := f.s.List(ctx)
	require.NoError(t, err)
	require.Len(t, items, 1)
}

func TestPortRetryAfterUncertainApply(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	a, b := f.running(t), f.running(t)
	in := PublishInput{Protocol: "tcp", Port: 8000, HostPort: 31000}
	f.host.proxyAddErr = errors.New("lost add confirmation")
	f.host.proxyRemoveErr = errors.New("lost remove confirmation")
	_, err := f.s.Publish(ctx, a, in)
	require.ErrorIs(t, err, f.host.proxyAddErr)
	require.ErrorIs(t, err, f.host.proxyRemoveErr)
	f.host.proxyAddErr = nil
	_, err = f.s.Publish(ctx, b, in)
	require.ErrorIs(t, err, ErrPortBusy)

	f.host.proxyRemoveErr = nil
	p, err := f.s.Publish(ctx, a, in)
	require.NoError(t, err)
	ports, err := f.s.Ports(ctx, a)
	require.NoError(t, err)
	require.Equal(t, []Port{p}, ports)
	require.NoError(t, f.s.Unpublish(ctx, a, p.ID))
	_, err = f.s.Publish(ctx, b, in)
	require.NoError(t, err)
}

func TestPortStartRollbackWhenPowerOffFails(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id, other := f.running(t), f.running(t)
	first := PublishInput{Name: "first", Port: 8080, Protocol: "tcp", HostPort: 31000}
	second := PublishInput{Name: "second", Port: 8081, Protocol: "tcp", HostPort: 31001}
	for _, in := range []PublishInput{first, second} {
		_, err := f.s.Publish(ctx, id, in)
		require.NoError(t, err)
	}
	require.NoError(t, f.s.Stop(ctx, id))
	f.host.occupied["tcp:31001"] = true
	f.host.stopErr = errors.New("instance did not stop")

	err := f.s.Start(ctx, id)
	require.ErrorIs(t, err, ErrPortBusy)
	require.ErrorIs(t, err, f.host.stopErr)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Failed, b.State)
	require.Equal(t, Running, f.host.instances[id].State)
	require.Empty(t, f.host.proxies[id])
	ports, err := f.s.Ports(ctx, id)
	require.NoError(t, err)
	require.Len(t, ports, 2)
	for _, p := range ports {
		require.Equal(t, PortReserved, p.State)
	}
	_, err = f.s.Publish(ctx, other, first)
	require.ErrorIs(t, err, ErrPortBusy)
}

func TestPortStartRetriesPendingUnpublish(t *testing.T) {
	ctx := t.Context()
	f := fixture(t)
	id, other := f.running(t), f.running(t)
	in := PublishInput{Name: "web", Port: 8080, Protocol: "tcp", HostPort: 31000}
	p, err := f.s.Publish(ctx, id, in)
	require.NoError(t, err)
	require.NoError(t, f.s.Stop(ctx, id))
	f.host.proxyRemoveErr = errors.New("proxy removal was not confirmed")
	require.ErrorIs(t, f.s.Unpublish(ctx, id, p.ID), f.host.proxyRemoveErr)

	require.ErrorIs(t, f.s.Start(ctx, id), f.host.proxyRemoveErr)
	b, err := f.s.Inspect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stopped, b.State)
	ports, err := f.s.Ports(ctx, id)
	require.NoError(t, err)
	require.Len(t, ports, 1)
	require.Equal(t, portRemoving, ports[0].State)

	f.host.proxyRemoveErr = nil
	require.NoError(t, f.s.Start(ctx, id))
	ports, err = f.s.Ports(ctx, id)
	require.NoError(t, err)
	require.Empty(t, ports)
	_, err = f.s.Publish(ctx, other, in)
	require.NoError(t, err)
}
