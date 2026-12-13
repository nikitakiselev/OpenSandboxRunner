package snx

import (
	"context"
	"errors"
	"sync"
	"time"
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

type Service struct {
	api        func() *contract
	daemon     context.Context
	activeExec sync.Map // execution ID -> *execProgress
	portMu     sync.Mutex
	portLocks  map[string]*portLock
	db         *Store
	host       Host
	cfg        Config
	now        func() time.Time
}

func New(db *Store, h Host, c Config, now func() time.Time) *Service {
	return NewWithContext(context.Background(), db, h, c, now)
}

func NewWithContext(ctx context.Context, db *Store, h Host, c Config, now func() time.Time) *Service {
	s := &Service{daemon: ctx, db: db, host: h, cfg: c, now: now, portLocks: map[string]*portLock{}}
	s.api = sync.OnceValue(func() *contract { return compileContract(s.cfg.Defaults) })
	return s
}

func hostError(id string, err error) error {
	var f *Fault
	if err == nil || errors.As(err, &f) {
		return err
	}
	return fault("incus_unavailable", id, err)
}

func (s *Service) Info(ctx context.Context) (Info, error) {
	info, _, err := s.host.Inventory(ctx)
	if err != nil {
		return Info{}, hostError("", err)
	}
	info.Defaults = s.cfg.Defaults
	info.Version = "v1"
	info.Capacity.KeepRAM = s.cfg.KeepRAM
	info.Capacity.KeepDisk = s.cfg.KeepDisk
	err = s.db.sql.QueryRowContext(ctx, "SELECT count(*) FROM sandboxes").Scan(&info.Count)
	return info, err
}

func (s *Service) Images(ctx context.Context) ([]Image, error) {
	_, images, err := s.host.Inventory(ctx)
	return images, hostError("", err)
}
