package snx

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"

	"github.com/lxc/incus/shared/api"
)

func proxyDevice(p Port) (string, map[string]string, error) {
	token, prefixed := strings.CutPrefix(p.ID, "port-")
	if decoded, err := hex.DecodeString(token); !prefixed || err != nil || len(decoded) != 16 {
		return "", nil, errors.New("invalid publication ID")
	}
	host, err := netip.ParseAddr(p.Host)
	if err != nil || !host.IsGlobalUnicast() || host.Zone() != "" || !validPortNumber(p.HostPort) {
		return "", nil, errors.New("invalid publication address")
	}
	if err = validatePort("", p.PublishInput); err != nil {
		return "", nil, err
	}
	return "snx-" + p.ID, map[string]string{
		"type": "proxy", "bind": "host", "nat": "false",
		"listen":  p.Protocol + ":" + net.JoinHostPort(host.String(), strconv.Itoa(p.HostPort)),
		"connect": p.Protocol + ":127.0.0.1:" + strconv.Itoa(p.Port),
	}, nil
}

// A matching local device proves the change is ours. An inherited device
// with the same name must not be overridden or removed.
func proxyUpdate(i *api.Instance, p Port, add bool) (map[string]map[string]string, error) {
	name, expected, err := proxyDevice(p)
	if err != nil {
		return nil, err
	}
	local, localExists := i.Devices[name]
	expanded, expandedExists := i.ExpandedDevices[name]
	if localExists != expandedExists || (localExists && (!maps.Equal(local, expected) || !maps.Equal(expanded, expected))) {
		return nil, fmt.Errorf("unexpected instance device %q", name)
	}
	if localExists == add {
		return nil, nil
	}
	devices := maps.Clone(i.Devices)
	if add {
		if devices == nil {
			devices = map[string]map[string]string{}
		}
		devices[name] = expected
	} else {
		delete(devices, name)
	}
	return devices, nil
}

func (h *IncusHost) Proxy(ctx context.Context, id string, p Port, add bool) error {
	client, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer client.Disconnect()
	i, etag, err := client.GetInstance(id)
	if err != nil {
		if !add && api.StatusErrorCheck(err, 404) {
			return nil
		}
		return err
	}
	if !owned(i, id) {
		return errors.New("instance ownership mismatch")
	}
	if add && i.StatusCode != api.Running {
		return errors.New("incus proxy requires a running instance")
	}
	devices, err := proxyUpdate(i, p, add)
	if err != nil || devices == nil {
		return err
	}
	request := i.Writable()
	request.Devices = devices
	err = waitIncus(client.UpdateInstance(id, request, etag))
	if add {
		return proxyAddError(err)
	}
	return err
}

func proxyAddError(err error) error {
	// Incus carries forkproxy bind errors in an operation's text status.
	if err != nil && (errors.Is(err, syscall.EADDRINUSE) || strings.Contains(strings.ToLower(err.Error()), "address already in use")) {
		return fmt.Errorf("%w: %w", ErrPortBusy, err)
	}
	return err
}
