package snx

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lxc/incus/client"
	"github.com/lxc/incus/shared/api"
	"github.com/stretchr/testify/require"
)

func TestIncusIsolation(t *testing.T) {
	c := Config{Bridge: "snxbr0", Profile: "snx", Pool: "snxpool", GPUPCI: "0000:01:00.0"}
	b := Sandbox{ID: "sbx-test", Fingerprint: "sha", Limits: DefaultConfig().Defaults}
	post := instanceRequest(c, b)
	require.Equal(t, "sha", post.Source.Fingerprint)
	require.Equal(t, "false", post.Config["security.privileged"])
	require.Equal(t, "true", post.Config["security.nesting"])
	require.Equal(t, "true", post.Devices["eth0"]["security.port_isolation"])
	require.Equal(t, "32GiB", post.Devices["root"]["size"])
	require.NotContains(t, post.Devices, "gpu")
	b.GPU = true
	post = instanceRequest(c, b)
	require.Equal(t, c.GPUPCI, post.Devices["gpu"]["pci"])
	i := api.Instance{Name: b.ID, Type: "container", InstancePut: post.InstancePut, ExpandedDevices: post.Devices, ExpandedConfig: post.Config}
	require.NoError(t, validateInstance(c, &i, b))
	i.ExpandedDevices["socket"] = map[string]string{"type": "disk", "source": "/run/docker.sock"}
	require.Error(t, validateInstance(c, &i, b))
	delete(i.ExpandedDevices, "socket")
	i.ExpandedConfig["raw.lxc"] = "bad"
	require.Error(t, validateInstance(c, &i, b))
	delete(i.ExpandedConfig, "raw.lxc")
	i.Config["user.snx.id"] = "other"
	require.False(t, owned(&i, b.ID))
}

type blockedProbe struct {
	incus.InstanceServer
	ctx          context.Context
	stallRequest bool
}

func (p *blockedProbe) GetInstance(id string) (*api.Instance, string, error) {
	return &api.Instance{Type: "container", Name: id, InstancePut: api.InstancePut{Config: map[string]string{"user.snx.id": id, "user.snx.managed": "true"}}}, "", nil
}
func (p *blockedProbe) Disconnect() {}
func (p *blockedProbe) ExecInstance(string, api.InstanceExecPost, *incus.InstanceExecArgs) (incus.Operation, error) {
	if p.stallRequest {
		select {
		case <-p.ctx.Done():
			return nil, p.ctx.Err()
		case <-time.After(time.Minute):
			return nil, errors.New("unbounded exec request")
		}
	}
	return &blockedOperation{}, nil
}

type blockedOperation struct{ incus.Operation }

func (*blockedOperation) Wait() error { time.Sleep(time.Minute); return errors.New("unbounded wait") }
func (*blockedOperation) WaitContext(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Minute):
		return errors.New("unbounded wait")
	}
}

func TestProbeTimeout(t *testing.T) {
	for _, request := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			start := time.Now()
			err := probe(ctx, func(c context.Context) (incus.InstanceServer, error) {
				return &blockedProbe{ctx: c, stallRequest: request}, nil
			}, "sbx-test", false)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Equal(t, 30*time.Second, time.Since(start))
		})
	}
}

func TestIncusLimitsDrift(t *testing.T) {
	c := Config{Bridge: "snxbr0", Profile: "snx", Pool: "snxpool", GPUPCI: "0000:01:00.0"}
	b := Sandbox{ID: "sbx-test", Limits: DefaultConfig().Defaults}
	for _, change := range []func(*Sandbox){
		func(b *Sandbox) { b.CPU = 8 }, func(b *Sandbox) { b.RAM = "16GiB" }, func(b *Sandbox) { b.Disk = "64GiB" }, func(b *Sandbox) { b.GPU = true },
	} {
		actual := b
		change(&actual)
		post := instanceRequest(c, actual)
		i := api.Instance{Name: b.ID, Type: "container", InstancePut: post.InstancePut, ExpandedDevices: post.Devices, ExpandedConfig: post.Config}
		require.Error(t, validateInstance(c, &i, b), "drifted limits: %+v", actual.Limits)
	}
}
