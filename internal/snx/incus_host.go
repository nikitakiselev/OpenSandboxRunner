package snx

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus/client"
	"github.com/lxc/incus/shared/api"
	"github.com/lxc/incus/shared/units"
	"golang.org/x/sys/unix"
)

type IncusHost struct {
	cfg    Config
	socket string
}

func NewIncusHost(c Config) *IncusHost {
	return &IncusHost{cfg: c, socket: "/var/lib/incus/unix.socket"}
}

var _ Host = (*IncusHost)(nil)

func (h *IncusHost) connect(ctx context.Context) (incus.InstanceServer, error) {
	return incus.ConnectIncusUnixWithContext(ctx, h.socket, nil)
}

func (h *IncusHost) Inventory(ctx context.Context) (Info, []Image, error) {
	client, err := h.connect(ctx)
	if err != nil {
		return Info{}, nil, err
	}
	defer client.Disconnect()
	resources, err := client.GetServerResources()
	if err != nil {
		return Info{}, nil, err
	}
	pool, err := client.GetStoragePoolResources(h.cfg.Pool)
	if err != nil {
		return Info{}, nil, err
	}
	var stat unix.Statfs_t
	if err = unix.Statfs("/", &stat); err != nil {
		return Info{}, nil, err
	}
	mem, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return Info{}, nil, err
	}
	var available int64
	for line := range strings.SplitSeq(string(mem), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			if _, err = fmt.Sscanf(line, "MemAvailable: %d kB", &available); err != nil {
				return Info{}, nil, err
			}
		}
	}
	info := Info{CPU: int64(resources.CPU.Total), GPUs: []string{}, Capacity: Capacity{
		RAMTotal: int64(resources.Memory.Total), RAMFree: available * 1024,
		PoolTotal: int64(pool.Space.Total), PoolFree: int64(pool.Space.Total) - int64(pool.Space.Used),
		HostFree: int64(stat.Bavail) * int64(stat.Bsize), KeepRAM: h.cfg.KeepRAM, KeepDisk: h.cfg.KeepDisk}}
	for _, card := range resources.GPU.Cards {
		if card.PCIAddress != "" && card.PCIAddress == h.cfg.GPUPCI {
			info.GPUs = append(info.GPUs, card.PCIAddress)
		}
	}
	all, err := client.GetImages()
	if err != nil {
		return Info{}, nil, err
	}
	images := []Image{}
	for _, img := range all {
		if img.Type != "container" {
			continue
		}
		item := Image{Aliases: []string{}, Fingerprint: img.Fingerprint, Properties: map[string]string{}}
		for _, a := range img.Aliases {
			item.Aliases = append(item.Aliases, a.Name)
		}
		for k, v := range img.Properties {
			if strings.HasPrefix(k, imagePortPrefix) {
				item.Properties[k] = v
			}
		}
		images = append(images, item)
	}
	return info, images, nil
}

func instanceRequest(c Config, b Sandbox) api.InstancesPost {
	devices := map[string]map[string]string{
		"root": {"type": "disk", "path": "/", "pool": c.Pool, "size": b.Disk},
		"eth0": {"type": "nic", "network": c.Bridge, "name": "eth0", "security.port_isolation": "true"},
	}
	if b.GPU {
		devices["gpu"] = map[string]string{"type": "gpu", "gputype": "physical", "pci": c.GPUPCI}
	}
	return api.InstancesPost{Name: b.ID, Type: api.InstanceTypeContainer,
		Source: api.InstanceSource{Type: "image", Fingerprint: b.Fingerprint},
		InstancePut: api.InstancePut{Profiles: []string{c.Profile}, Devices: devices, Config: map[string]string{
			"user.snx.managed": "true", "user.snx.id": b.ID, "security.nesting": "true", "security.privileged": "false",
			"security.guestapi": "false", "boot.autostart": "false",
			"limits.cpu": strconv.FormatInt(b.CPU, 10), "limits.memory": b.RAM, "limits.memory.enforce": "hard", "limits.memory.swap": "false",
		}}}
}

func owned(i *api.Instance, id string) bool {
	return id != "" && i.Name == id && i.Type == "container" && i.Config["user.snx.managed"] == "true" && i.Config["user.snx.id"] == id
}

func validateInstance(c Config, i *api.Instance, b Sandbox) error {
	if !owned(i, b.ID) || !slices.Equal(i.Profiles, []string{c.Profile}) {
		return errors.New("instance ownership or profile mismatch")
	}
	expected := instanceRequest(c, b)
	for key, v := range expected.Config {
		if v == "" || i.ExpandedConfig[key] != v {
			return fmt.Errorf("invalid instance config %s", key)
		}
	}
	for key := range i.ExpandedConfig {
		if _, ok := expected.Config[key]; !ok && !strings.HasPrefix(key, "volatile.") && !strings.HasPrefix(key, "image.") && !strings.HasPrefix(key, "user.") {
			return fmt.Errorf("unexpected instance config %s", key)
		}
	}
	if !maps.EqualFunc(expected.Devices, i.ExpandedDevices, maps.Equal[map[string]string, map[string]string]) {
		return errors.New("unexpected expanded instance devices")
	}
	return nil
}

func (h *IncusHost) checkProfile(client incus.InstanceServer) error {
	c := h.cfg
	network, _, err := client.GetNetwork(c.Bridge)
	if err != nil {
		return err
	}
	if !network.Managed || network.Type != "bridge" {
		return errors.New("managed bridge required")
	}
	profile, _, err := client.GetProfile(c.Profile)
	if err != nil {
		return err
	}
	for name, dev := range profile.Devices {
		if name == "root" && dev["type"] == "disk" && dev["path"] == "/" && dev["source"] == "" && dev["pool"] == c.Pool {
			continue
		}
		if name == "eth0" && dev["type"] == "nic" && dev["network"] == c.Bridge {
			continue
		}
		return fmt.Errorf("unexpected profile device %q", name)
	}
	for key := range profile.Config {
		if strings.HasPrefix(key, "user.") || key == "security.nesting" || key == "security.privileged" && profile.Config[key] == "false" {
			continue
		}
		return fmt.Errorf("unexpected profile config %s", key)
	}
	return nil
}

func waitIncus(op incus.Operation, err error) error {
	if err != nil {
		return err
	}
	return op.Wait()
}

func (h *IncusHost) Provision(ctx context.Context, b Sandbox) error {
	client, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer client.Disconnect()
	if err = h.checkProfile(client); err != nil {
		return err
	}
	if err = waitIncus(client.CreateInstance(instanceRequest(h.cfg, b))); err != nil {
		return err
	}
	if err = h.power(client, b, true); err != nil {
		return err
	}
	return probe(ctx, h.connect, b.ID, true)
}

func (h *IncusHost) Power(ctx context.Context, b Sandbox, on bool) error {
	client, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer client.Disconnect()
	return h.power(client, b, on)
}

func (h *IncusHost) power(client incus.InstanceServer, b Sandbox, on bool) error {
	id := b.ID
	i, _, err := client.GetInstance(id)
	if err != nil {
		return err
	}
	if !owned(i, id) {
		return errors.New("instance ownership mismatch")
	}
	action, status := "stop", api.Stopped
	if on {
		if err = h.checkProfile(client); err != nil {
			return err
		}
		if err = validateInstance(h.cfg, i, b); err != nil {
			return err
		}
		// A dir pool may silently skip size enforcement. Incus reads project
		// quota usage for this API and rejects volumes without quota support.
		vol, err := client.GetStoragePoolVolumeState(h.cfg.Pool, "container", id)
		if err != nil {
			return fmt.Errorf("root quota: %w", err)
		}
		size, err := units.ParseByteSizeString(b.Disk)
		if err != nil || size <= 0 || vol.Usage == nil || vol.Usage.Total != size {
			return errors.New("unable to confirm root quota")
		}
		action, status = "start", api.Running
	}
	if i.StatusCode == status {
		return nil
	}
	if err = waitIncus(client.UpdateInstanceState(id, api.InstanceStatePut{Action: action, Force: !on}, "")); err != nil {
		return err
	}
	i, _, err = client.GetInstance(id)
	if err != nil {
		return err
	}
	if !owned(i, id) || i.StatusCode != status {
		return fmt.Errorf("%s not confirmed for %s", action, id)
	}
	return nil
}

func guestCommand(ctx context.Context, client incus.InstanceServer, id string, argv ...string) error {
	op, err := client.ExecInstance(id, api.InstanceExecPost{Command: argv}, nil)
	if err != nil {
		return err
	}
	if err = op.WaitContext(ctx); err != nil {
		return err
	}
	code, ok := op.Get().Metadata["return"].(float64)
	if !ok || code != 0 {
		return fmt.Errorf("%s failed or missing exit status", argv[0])
	}
	return nil
}

// The Incus client binds HTTP calls to its connection context. Give the
// request, readiness retries, operation wait and initialization one deadline.
func probe(ctx context.Context, connect func(context.Context) (incus.InstanceServer, error), id string, initialize bool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, err := connect(ctx)
	if err != nil {
		return err
	}
	defer client.Disconnect()
	i, _, err := client.GetInstance(id)
	if err != nil {
		return err
	}
	if !owned(i, id) {
		return errors.New("instance ownership mismatch")
	}
	for {
		err := guestCommand(ctx, client, id, "/bin/true")
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(250 * time.Millisecond):
		}
	}
	if initialize {
		return guestCommand(ctx, client, id, "/bin/sh", "-ec", "mkdir -p /var/lib/snx/trees; mkdir /var/lib/snx/trees/empty; ln -sT /var/lib/snx/trees/empty /workspace")
	}
	return nil
}

func (h *IncusHost) Probe(ctx context.Context, id string) error {
	return probe(ctx, h.connect, id, false)
}

func (h *IncusHost) Instances(ctx context.Context) ([]Instance, error) {
	client, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer client.Disconnect()
	all, err := client.GetInstances(api.InstanceTypeContainer)
	if err != nil {
		return nil, err
	}
	out := make([]Instance, 0, len(all))
	for _, i := range all {
		id := i.Config["user.snx.id"]
		out = append(out, Instance{Name: i.Name, ID: id, Managed: owned(&i, id), State: SandboxState(strings.ToLower(i.Status))})
	}
	return out, nil
}

func (h *IncusHost) Destroy(ctx context.Context, id string) error {
	client, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer client.Disconnect()
	if err = h.power(client, Sandbox{ID: id}, false); err != nil {
		if api.StatusErrorCheck(err, 404) {
			return nil
		}
		return err
	}
	return waitIncus(client.DeleteInstance(id))
}
