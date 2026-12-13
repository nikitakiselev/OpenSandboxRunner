package snx

import (
	"testing"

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
	require.NoError(t, validateInstance(c, &i, b.ID))
	i.ExpandedDevices["socket"] = map[string]string{"type": "disk", "source": "/run/docker.sock"}
	require.Error(t, validateInstance(c, &i, b.ID))
	delete(i.ExpandedDevices, "socket")
	i.ExpandedConfig["raw.lxc"] = "bad"
	require.Error(t, validateInstance(c, &i, b.ID))
	delete(i.ExpandedConfig, "raw.lxc")
	i.Config["user.snx.id"] = "other"
	require.False(t, owned(&i, b.ID))
}
