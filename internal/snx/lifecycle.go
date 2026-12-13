package snx

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lxc/incus/shared/units"
)

type sandboxConfig struct {
	Template string `json:"template"`
	Limits
}

func valueOr[T any](v *T, def T) T {
	if v != nil {
		return *v
	}
	return def
}

func checkHardware(b Sandbox, info Info, c Config) error {
	if b.CPU < 1 || b.CPU > info.CPU {
		return fault("invalid_request", b.ID, fmt.Errorf("cpu must be between 1 and %d", info.CPU))
	}
	if b.GPU && (c.GPUPCI == "" || !slices.Contains(info.GPUs, c.GPUPCI)) {
		f := fault("insufficient_resources", b.ID, fmt.Errorf("GPU %q unavailable: %w", c.GPUPCI, ErrResources))
		f.Details["requested"] = map[string]bool{"gpu": true}
		f.Details["available"] = map[string]bool{"gpu": false}
		return f
	}
	return nil
}

func (s *Service) Create(ctx context.Context, in CreateInput) (Sandbox, error) {
	if strings.TrimSpace(in.Template) == "" {
		return Sandbox{}, fault("invalid_request", "", errors.New("template required"))
	}
	info, images, err := s.host.Inventory(ctx)
	if err != nil {
		return Sandbox{}, hostError("", err)
	}
	var image Image
	for _, img := range images {
		if img.Fingerprint == in.Template {
			image = img
			break
		}
		if slices.Contains(img.Aliases, in.Template) {
			image = img
		}
	}
	if image.Fingerprint == "" {
		return Sandbox{}, fault("not_found", "", fmt.Errorf("local template %q: %w", in.Template, ErrNotFound))
	}
	ports, err := imagePorts(image)
	if err != nil {
		return Sandbox{}, err
	}
	for _, request := range in.Publish {
		if err = validatePort("", request); err != nil {
			return Sandbox{}, err
		}
	}
	ports = append(ports, in.Publish...)
	// Assign explicit ports first so automatic choices cannot take them.
	slices.SortStableFunc(ports, func(a, b PublishInput) int {
		switch {
		case a.HostPort != 0 && b.HostPort == 0:
			return -1
		case a.HostPort == 0 && b.HostPort != 0:
			return 1
		default:
			return 0
		}
	})
	var random [16]byte
	rand.Read(random[:])
	id := "sbx-" + hex.EncodeToString(random[:])
	d := s.cfg.Defaults
	b := Sandbox{
		ID: id, Name: valueOr(in.Name, id), Template: in.Template, Fingerprint: image.Fingerprint,
		CreatedAt: s.now().UTC(), State: Creating,
		Limits: Limits{
			CPU: valueOr(in.CPU, d.CPU), RAM: valueOr(in.RAM, d.RAM), Disk: valueOr(in.Disk, d.Disk),
			GPU: valueOr(in.GPU, d.GPU), TTL: valueOr(in.TTL, d.TTL),
		},
	}
	if err = checkHardware(b, info, s.cfg); err != nil {
		return Sandbox{}, err
	}
	ram, re := units.ParseByteSizeString(b.RAM)
	disk, de := units.ParseByteSizeString(b.Disk)
	ttl, te := time.ParseDuration(b.TTL)
	if strings.TrimSpace(b.Name) == "" || re != nil || de != nil || te != nil || ram <= 0 || disk <= 0 || ttl < 0 {
		return Sandbox{}, fault("invalid_request", "", errors.New("invalid name, ram, disk or ttl"))
	}
	if ttl > 0 {
		b.ExpiresAt = new(b.CreatedAt.Add(ttl))
	}
	info.Capacity.KeepRAM = s.cfg.KeepRAM
	info.Capacity.KeepDisk = s.cfg.KeepDisk
	unlock := s.lockPorts(id)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	err = s.db.reserve(ctx, Reservation{ID: id, Name: b.Name, CPU: b.CPU, RAM: ram, Disk: disk}, info.Capacity, &b)
	if err != nil {
		return Sandbox{}, err
	}
	// Once submitted, await completion even if the caller disconnects.
	ctx = context.WithoutCancel(ctx)
	err = s.host.Provision(ctx, b)
	if err == nil {
		err = s.host.Probe(ctx, id)
	}
	for _, request := range ports {
		if err != nil {
			break
		}
		_, err = s.publish(ctx, id, request)
	}
	owner := newToken()
	if err == nil {
		err = s.admitBootstrap(ctx, id, owner)
	}
	if err != nil {
		return Sandbox{}, s.rollbackCreate(ctx, id, hostError(id, err))
	}
	// Never keep a port lock across an image hook. Stop and removal must
	// remain available while the new instance is being initialized.
	unlock()
	unlock = nil
	defer s.releaseOperation(id, owner)
	ctx = context.WithValue(ctx, workspaceOwner{}, owner)
	err = s.bootstrap(ctx, id)
	result, readErr := s.Inspect(ctx, id)
	if result.Workspace.State == WorkspaceFailed {
		// A diagnostic sandbox is a successful allocation, with Retry available.
		return result, readErr
	}
	return result, errors.Join(err, readErr)
}

func (s *Service) rollbackCreate(ctx context.Context, id string, cause error) error {
	if err := s.transition(ctx, id, Creating, Deleting, cause.Error()); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, s.cleanup(ctx, id))
}

func (s *Service) transition(ctx context.Context, id string, from, to SandboxState, msg string) error {
	res, err := s.db.sql.ExecContext(ctx, "UPDATE sandboxes SET state=?,error=? WHERE id=? AND state=?", to, msg, id, from)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return fault("busy", id, ErrBusy)
	}
	return err
}

func (s *Service) Stop(ctx context.Context, id string) error {
	unlock := s.lockPorts(id)
	defer unlock()
	b, err := s.Inspect(ctx, id)
	if err == nil && s.expired(b) {
		return fault("expired", id, ErrExpired)
	}
	if err != nil || b.State == Stopped {
		return err
	}
	if b.State != Running && b.State != Failed {
		return fault("busy", id, ErrBusy)
	}
	if err = s.transition(ctx, id, b.State, Stopping, ""); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	progress, err := s.currentExec(ctx, id)
	if err != nil {
		return errors.Join(err, s.transition(ctx, id, Stopping, Failed, err.Error()))
	}
	if progress != nil {
		<-progress.submitted
	}
	if err = s.host.Power(ctx, b, false); err != nil {
		return errors.Join(hostError(id, err), s.transition(ctx, id, Stopping, Failed, err.Error()))
	}
	if err = s.interruptStopped(ctx, id); err != nil {
		return err
	}
	if err = s.stopPorts(ctx, id); err != nil {
		return errors.Join(err, s.transition(ctx, id, Stopping, Failed, err.Error()))
	}
	if err = s.db.Stopped(id); err != nil {
		return err
	}
	return s.pruneStopped(ctx, id)
}

func (s *Service) Start(ctx context.Context, id string) error {
	unlock := s.lockPorts(id)
	defer unlock()
	b, err := s.Inspect(ctx, id)
	if err == nil && s.expired(b) {
		return fault("expired", id, ErrExpired)
	}
	if err != nil || b.State == Running {
		return err
	}
	if b.State != Stopped {
		return fault("busy", id, ErrBusy)
	}
	info, err := s.Info(ctx)
	if err != nil {
		return err
	}
	if err = checkHardware(b, info, s.cfg); err != nil {
		return err
	}
	if err = s.reconcilePorts(ctx, id); err != nil {
		return err
	}
	if s.expired(b) {
		return fault("expired", id, ErrExpired)
	}
	if err = s.db.Reserve(ctx, Reservation{ID: id}, info.Capacity); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	err = s.host.Power(ctx, b, true)
	if err == nil {
		err = s.host.Probe(ctx, id)
	}
	if err == nil {
		err = s.restorePorts(ctx, id)
	}
	if err == nil {
		err = s.startDelivery(ctx, id)
	}
	if err == nil {
		return nil
	}
	return s.rollbackStart(ctx, b, err)
}

func (s *Service) rollbackStart(ctx context.Context, b Sandbox, cause error) error {
	id := b.ID
	failure := hostError(id, cause)
	if stopErr := s.host.Power(ctx, b, false); stopErr != nil {
		return s.recordFailure(ctx, id, Failed, errors.Join(failure, hostError(id, stopErr), s.detachPorts(ctx, id)))
	}
	if stopErr := s.stopPorts(ctx, id); stopErr != nil {
		return s.recordFailure(ctx, id, Failed, errors.Join(failure, stopErr))
	}
	if err := s.db.Stopped(id); err != nil {
		return errors.Join(failure, err)
	}
	return s.recordFailure(ctx, id, Stopped, failure)
}

const sandboxSelect = `SELECT s.id,s.name,s.fingerprint,s.config,s.state,s.created_at,s.expires_at,s.error,
 w.state,w.requested_sha,w.active_sha,w.phase,w.updated_at,w.error,
 (SELECT json_group_object(command,id) FROM executions WHERE rowid IN
 (SELECT max(rowid) FROM executions WHERE sandbox_id=s.id AND id LIKE 'hook-%' GROUP BY command))
 FROM sandboxes s JOIN workspace w ON s.id=w.id`

func (s *Service) scanSandbox(row interface{ Scan(...any) error }) (Sandbox, error) {
	var b Sandbox
	var created, updated, raw, hooks string
	var expires *string
	w := &b.Workspace
	err := row.Scan(&b.ID, &b.Name, &b.Fingerprint, &raw, &b.State, &created, &expires, &b.Error, &w.State, &w.RequestedSHA, &w.ActiveSHA, &w.Phase, &updated, &w.Error, &hooks)
	if err != nil {
		return Sandbox{}, err
	}
	var cfg sandboxConfig
	if err = json.Unmarshal([]byte(raw), &cfg); err != nil {
		return Sandbox{}, err
	}
	b.Template, b.Limits = cfg.Template, cfg.Limits
	if b.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return Sandbox{}, err
	}
	if w.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return Sandbox{}, err
	}
	if expires != nil {
		t, err := time.Parse(time.RFC3339Nano, *expires)
		if err != nil {
			return Sandbox{}, err
		}
		b.ExpiresAt = &t
	}
	if err = json.Unmarshal([]byte(hooks), &w.Hooks); err != nil {
		return Sandbox{}, err
	}
	if b.State != Creating && w.Phase != "bootstrap" && w.Phase != "post-create" {
		b.GitURL = "http://" + s.cfg.Listen + "/git/" + b.ID + ".git"
	}
	return b, nil
}

func (s *Service) Inspect(ctx context.Context, id string) (Sandbox, error) {
	b, err := s.scanSandbox(s.db.sql.QueryRowContext(ctx, sandboxSelect+" WHERE s.id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Sandbox{}, fault("not_found", id, ErrNotFound)
	}
	return b, err
}

func (s *Service) List(ctx context.Context) ([]Sandbox, error) {
	rows, err := s.db.sql.QueryContext(ctx, sandboxSelect+" ORDER BY s.created_at,s.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Sandbox{}
	for rows.Next() {
		b, err := s.scanSandbox(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	return items, rows.Err()
}
