package snx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// A renamed instance must not be mistaken for an absent one. A matching
// name alone is likewise insufficient authority to change an instance.
func (s *Service) instance(ctx context.Context, id string) (*Instance, error) {
	all, err := s.host.Instances(ctx)
	if err != nil {
		return nil, hostError(id, err)
	}
	var match *Instance
	for _, i := range all {
		if i.Name != id && i.ID != id {
			continue
		}
		if match != nil || i.Name != id || i.ID != id || !i.Managed {
			return nil, fault("conflict", id, fmt.Errorf("instance ownership mismatch for %s", id))
		}
		match = &i
	}
	// Incus may have started a previously stopped container while SNX was
	// down. Account for it even if subsequent power-off fails.
	if match != nil && match.State != Stopped {
		if _, err = s.db.sql.ExecContext(ctx, "UPDATE sandboxes SET reserved_cpu=cpu,reserved_ram=ram WHERE id=? AND reserved_ram=0", id); err != nil {
			return nil, err
		}
		if match.State != Running {
			return nil, fmt.Errorf("unconfirmed instance state %q", match.State)
		}
	}
	return match, nil
}

// Preserve the original failure (e.g. provisioning) alongside the latest
// cleanup error, without growing the message on each retry.
func (s *Service) recordFailure(ctx context.Context, id string, state SandboxState, cause error) error {
	_, err := s.db.sql.ExecContext(ctx, `UPDATE sandboxes SET state=?,error=CASE
 WHEN error='' OR error=? THEN ? ELSE substr(error,1,instr(error||char(10),char(10))-1)||char(10)||? END
 WHERE id=?`, state, cause.Error(), cause.Error(), cause.Error(), id)
	return errors.Join(cause, err)
}

func (s *Service) Sweep(ctx context.Context) error { return s.reconcile(ctx, false) }

// ErrRecoveryBlocked means startup reconciliation could not finish globally.
// Individual failures are recorded on their sandboxes and do not block admission.
var ErrRecoveryBlocked = errors.New("startup recovery incomplete")

// Recover runs before admission. Only Sweep may run alongside requests.
func (s *Service) Recover(ctx context.Context) error {
	if _, err := s.host.Instances(ctx); err != nil {
		return errors.Join(ErrRecoveryBlocked, err)
	}
	err := s.reconcile(ctx, true)
	if ctx.Err() != nil {
		return errors.Join(ErrRecoveryBlocked, err, ctx.Err())
	}
	if err != nil && !errors.Is(err, ErrRecoveryBlocked) {
		if _, checkErr := s.host.Instances(ctx); checkErr != nil {
			return errors.Join(ErrRecoveryBlocked, err, checkErr)
		}
	}
	return err
}

func (s *Service) reconcile(ctx context.Context, startup bool) error {
	items, err := s.List(ctx)
	if err != nil {
		if startup {
			return errors.Join(ErrRecoveryBlocked, err)
		}
		return err
	}
	var result error
	for _, b := range items {
		if ctx.Err() != nil {
			return errors.Join(result, ctx.Err())
		}
		if !startup && b.State != Deleting && !s.expired(b) {
			continue
		}
		if err = s.reconcileOne(ctx, b.ID, startup); err != nil {
			result = errors.Join(result, fmt.Errorf("%s: %w", b.ID, err))
		}
	}
	return result
}

func (s *Service) reconcileOne(ctx context.Context, id string, startup bool) error {
	unlock := s.lockPorts(id)
	defer unlock()
	// A TTL extension or manual removal might have won the lock.
	b, err := s.Inspect(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if b.State == Deleting || s.expired(b) || (startup && b.State == Creating) {
		return s.removeLocked(ctx, b)
	}
	if !startup {
		return nil
	}
	i, err := s.instance(ctx, id)
	var f *Fault
	if errors.As(err, &f) && f.Code == "incus_unavailable" {
		return errors.Join(ErrRecoveryBlocked, err)
	}
	if err == nil && i == nil {
		err = fault("not_found", id, fmt.Errorf("missing instance %s: %w", id, ErrNotFound))
	}
	if err == nil {
		err = s.recoverOwned(ctx, b, i.State)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && b.State == Starting && i.State == Running {
			return s.rollbackStart(ctx, b, err)
		}
	}
	if err != nil {
		return s.recordFailure(ctx, id, Failed, err)
	}
	if i.State == Stopped || b.State == Stopping || b.State == Stopped {
		return s.pruneStopped(ctx, id)
	}
	return nil
}

func (s *Service) recoverOwned(ctx context.Context, b Sandbox, actual SandboxState) error {
	id := b.ID
	if actual == Stopped || b.State == Stopping || b.State == Stopped {
		if actual != Stopped {
			if err := s.host.Power(ctx, b, false); err != nil {
				return hostError(id, err)
			}
		}
		if err := s.interruptStopped(ctx, id); err != nil {
			return err
		}
		if err := s.stopPorts(ctx, id); err != nil {
			return err
		}
		return s.db.Stopped(id)
	}
	if b.State != Starting && b.State != Running && b.State != Failed {
		return fmt.Errorf("unknown sandbox state %q", b.State)
	}
	if err := s.recoverWorkspace(ctx, id); err != nil {
		return err
	}
	if err := s.recoverCommand(ctx, id); err != nil {
		return err
	}
	if b.State == Failed {
		return s.detachPorts(ctx, id)
	}
	if err := s.reconcilePorts(ctx, id); err != nil {
		return err
	}
	if b.State == Starting {
		if err := s.host.Probe(ctx, id); err != nil {
			return hostError(id, err)
		}
	}
	if err := s.restorePorts(ctx, id); err != nil {
		return err
	}
	if b.State == Starting {
		return s.startDelivery(ctx, id)
	}
	return s.recoverDelivery(ctx, id)
}

func (s *Service) recoverCommand(ctx context.Context, id string) error {
	var owner, op string
	err := s.db.sql.QueryRowContext(ctx, "SELECT owner,incus_id FROM operations WHERE id=? AND phase='exec'", id).Scan(&owner, &op)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.observeExec(ctx, id, owner, op)
}
