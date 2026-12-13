package snx

import (
	"errors"
	"testing"

	"github.com/lxc/incus/shared/api"
	"github.com/stretchr/testify/require"
)

func TestIncusPortDevice(t *testing.T) {
	p := Port{ID: "port-0123456789abcdef0123456789abcdef", Host: "192.168.88.68",
		PublishInput: PublishInput{Protocol: "udp", Port: 8125, HostPort: 31000}}
	name, device, err := proxyDevice(p)
	require.NoError(t, err)
	require.Equal(t, "snx-port-0123456789abcdef0123456789abcdef", name)
	require.Equal(t, map[string]string{
		"type": "proxy", "listen": "udp:192.168.88.68:31000", "connect": "udp:127.0.0.1:8125",
		"bind": "host", "nat": "false",
	}, device)
	_, _, err = proxyDevice(Port{ID: p.ID, Host: "0.0.0.0", PublishInput: p.PublishInput})
	require.Error(t, err)
}

func TestIncusPortOwnership(t *testing.T) {
	p := Port{ID: "port-0123456789abcdef0123456789abcdef", Host: "192.168.88.68",
		PublishInput: PublishInput{Protocol: "tcp", Port: 8000, HostPort: 31000}}
	name, expected, err := proxyDevice(p)
	require.NoError(t, err)
	i := &api.Instance{ExpandedDevices: map[string]map[string]string{name: expected}}
	_, err = proxyUpdate(i, p, false)
	require.Error(t, err, "an inherited device cannot be removed")
	i.Devices = map[string]map[string]string{name: {"type": "disk"}}
	_, err = proxyUpdate(i, p, true)
	require.Error(t, err, "a different local device cannot be overwritten")
	i.Devices = map[string]map[string]string{"eth0": {"type": "nic"}}
	delete(i.ExpandedDevices, name)
	devices, err := proxyUpdate(i, p, true)
	require.NoError(t, err)
	require.Equal(t, expected, devices[name])
	require.Equal(t, "nic", devices["eth0"]["type"])
	require.NotContains(t, i.Devices, name)
	i.Devices = devices
	i.ExpandedDevices[name] = expected
	devices, err = proxyUpdate(i, p, false)
	require.NoError(t, err)
	require.NotContains(t, devices, name)
	require.Equal(t, "nic", devices["eth0"]["type"])
}

func TestIncusPortCollision(t *testing.T) {
	err := errors.New("Error occurred when starting proxy device: Error: listen udp 192.168.88.68:31000: bind: address already in use")
	require.ErrorIs(t, proxyAddError(err), ErrPortBusy)
	other := errors.New("listen tcp 192.168.88.68:31000: bind: cannot assign requested address")
	require.ErrorIs(t, proxyAddError(other), other)
	require.NotErrorIs(t, proxyAddError(other), ErrPortBusy)
}
