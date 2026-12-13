package snx

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

func (s *Service) expired(b Sandbox) bool {
	return b.ExpiresAt != nil && !s.now().Before(*b.ExpiresAt)
}

func (s *Service) SetTTL(ctx context.Context, id, ttl string) (Sandbox, error) {
	d, err := time.ParseDuration(ttl)
	if err != nil || d < 0 {
		return Sandbox{}, fault("invalid_request", id, errors.New("invalid ttl"))
	}
	unlock := s.lockPorts(id)
	defer unlock()
	b, err := s.Inspect(ctx, id)
	if err != nil {
		return Sandbox{}, err
	}
	now := s.now().UTC()
	if b.ExpiresAt != nil && !now.Before(*b.ExpiresAt) {
		return Sandbox{}, fault("expired", id, ErrExpired)
	}
	if b.State == Deleting {
		return Sandbox{}, fault("busy", id, ErrBusy)
	}
	b.TTL = ttl
	raw, err := json.Marshal(sandboxConfig{b.Template, b.Limits})
	if err != nil {
		return Sandbox{}, err
	}
	var deadline *string
	if d > 0 {
		deadline = new(now.Add(d).Format(time.RFC3339Nano))
	}
	if _, err = s.db.sql.ExecContext(ctx, "UPDATE sandboxes SET config=?,expires_at=? WHERE id=?", string(raw), deadline, id); err != nil {
		return Sandbox{}, err
	}
	return s.Inspect(ctx, id)
}

func (s *Service) Remove(ctx context.Context, id string) error {
	unlock := s.lockPorts(id)
	defer unlock()
	b, err := s.Inspect(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.removeLocked(context.WithoutCancel(ctx), b)
}

func (s *Service) removeLocked(ctx context.Context, b Sandbox) error {
	if b.State != Deleting {
		if err := s.transition(ctx, b.ID, b.State, Deleting, b.Error); err != nil {
			return err
		}
	}
	return s.cleanup(ctx, b.ID)
}

// The deletion marker excludes new operations. Never hold a SQLite transaction
// while an admitted operation drains or while waiting for Incus.
func (s *Service) cleanup(ctx context.Context, id string) error {
	if err := s.destroy(ctx, id); err != nil {
		return s.recordFailure(ctx, id, Deleting, err)
	}
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO retired_ids(id) VALUES(?)", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM sandboxes WHERE id=? AND state=?", id, Deleting); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) destroy(ctx context.Context, id string) error {
	i, err := s.instance(ctx, id)
	if err != nil || i == nil {
		return err
	}
	if i.State == Running {
		if err = s.grace(ctx, id); err != nil {
			return err
		}
		b, err := s.Inspect(ctx, id)
		if err != nil {
			return err
		}
		if err = s.host.Power(ctx, b, false); err != nil {
			return hostError(id, err)
		}
	}
	if err = s.markInterrupted(ctx, id); err != nil {
		return err
	}
	// Keep disk, name and port assignments until destruction is confirmed.
	if _, err = s.db.sql.ExecContext(ctx, "UPDATE sandboxes SET reserved_cpu=0,reserved_ram=0 WHERE id=?", id); err != nil {
		return err
	}
	if err = s.stopPorts(ctx, id); err != nil {
		return err
	}
	return hostError(id, s.host.Destroy(ctx, id))
}

func (s *Service) grace(ctx context.Context, id string) error {
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		var busy bool
		if err := s.db.sql.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM operations WHERE id=?)", id).Scan(&busy); err != nil || !busy {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return nil
		case <-s.daemon.Done():
			return nil
		case <-poll.C:
		}
	}
}
