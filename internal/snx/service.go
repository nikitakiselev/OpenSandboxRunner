package snx

import (
	"context"
	"errors"
	"sync"
	"time"
)

type Service struct {
	api        func() *contract
	daemon     context.Context
	observers  sync.Map // execution ID -> live Incus observer
	deliveries sync.Map // sandbox ID -> owner of live delivery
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
