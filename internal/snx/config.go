package snx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lxc/incus/shared/units"
)

type Config struct {
	Listen   string `json:"listen"`
	Pool     string `json:"pool"`
	Bridge   string `json:"bridge"`
	Profile  string `json:"profile"`
	GPUPCI   string `json:"gpu_pci"`
	PortMin  int    `json:"port_min"`
	PortMax  int    `json:"port_max"`
	KeepRAM  int64  `json:"keep_ram"`
	KeepDisk int64  `json:"keep_disk"`
	Defaults Limits `json:"defaults"`
}

func DefaultConfig() Config {
	return Config{PortMin: 31000, PortMax: 31999, KeepRAM: 4 << 30, KeepDisk: 30 << 30, Defaults: Limits{CPU: 4, RAM: "8GiB", Disk: "32GiB", TTL: "24h"}}
}

var pciAddress = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[01][0-9a-f]\.[0-7]$`)

func LoadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	cfg := DefaultConfig()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err = dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return Config{}, fmt.Errorf("%s: expected one configuration object", path)
	}
	if err = cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func (c Config) validate() error {
	host, service, _ := net.SplitHostPort(c.Listen)
	ip, _ := netip.ParseAddr(host)
	port, _ := strconv.Atoi(service)
	if !ip.Is4() || !ip.IsGlobalUnicast() || !validPortNumber(port) || service != strconv.Itoa(port) {
		return errors.New("listen requires a concrete LAN IPv4 address and numeric port")
	}
	if strings.TrimSpace(c.Pool) == "" || strings.TrimSpace(c.Bridge) == "" || strings.TrimSpace(c.Profile) == "" {
		return errors.New("pool, bridge and profile are required")
	}
	if !validPortNumber(c.PortMin) || !validPortNumber(c.PortMax) || c.PortMin > c.PortMax ||
		(port >= c.PortMin && port <= c.PortMax) {
		return errors.New("publication port range must be valid and exclude the listen port")
	}
	if (c.GPUPCI != "" && !pciAddress.MatchString(c.GPUPCI)) || (c.Defaults.GPU && c.GPUPCI == "") {
		return errors.New("gpu_pci requires a lowercase PCI address when GPU is configured")
	}
	if c.KeepRAM < 0 || c.KeepDisk < 0 {
		return errors.New("keep_ram and keep_disk require nonnegative byte counts")
	}
	ram, ramErr := units.ParseByteSizeString(c.Defaults.RAM)
	disk, diskErr := units.ParseByteSizeString(c.Defaults.Disk)
	ttl, ttlErr := time.ParseDuration(c.Defaults.TTL)
	if c.Defaults.CPU <= 0 || ramErr != nil || ram <= 0 || diskErr != nil || disk <= 0 || ttlErr != nil || ttl < 0 {
		return errors.New("defaults require positive cpu, ram and disk, and nonnegative ttl")
	}
	return nil
}
