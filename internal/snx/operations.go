package snx

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"
)

var ErrExpired = errors.New("sandbox expired")

func newToken() string {
	var buf [16]byte
	rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

// BEGIN IMMEDIATE serializes the deadline and state checks with reservation.
// A stale release must never remove another operation after stop/start.
func (s *Service) reserveOperation(ctx context.Context, id, kind, owner string, e *Execution) error {
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state SandboxState
	var expiry *string
	err = tx.QueryRowContext(ctx, "SELECT state,expires_at FROM sandboxes WHERE id=?", id).Scan(&state, &expiry)
	if errors.Is(err, sql.ErrNoRows) {
		return fault("not_found", id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if expiry != nil {
		deadline, err := time.Parse(time.RFC3339Nano, *expiry)
		if err != nil {
			return err
		}
		if !s.now().Before(deadline) {
			return fault("expired", id, ErrExpired)
		}
	}
	if state != Running {
		return fault("busy", id, ErrBusy)
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO operations(id,owner,phase) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING", id, owner, kind)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fault("busy", id, ErrBusy)
	}
	if e != nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO executions(id,sandbox_id,state,command,started_at) VALUES(?,?,?,?,?)", e.ID, id, e.State, e.Command, e.StartedAt.Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) claim(ctx context.Context, id, kind string) (func(), error) {
	owner := newToken()
	if err := s.reserveOperation(ctx, id, kind, owner, nil); err != nil {
		return nil, err
	}
	return func() {
		if _, err := s.db.sql.Exec("DELETE FROM operations WHERE id=? AND owner=?", id, owner); err != nil {
			slog.Error("release operation", "sandbox", id, "error", err)
		}
	}, nil
}

// Stopping already excludes new claims. Let a previously admitted launch
// finish submitting before power-off, never wait for the command itself.
func (s *Service) awaitLaunch(ctx context.Context, id string) error {
	var owner string
	err := s.db.sql.QueryRowContext(ctx, "SELECT owner FROM operations WHERE id=?", id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if ready, ok := s.launching.Load(owner); ok {
		<-ready.(chan struct{})
	}
	return nil
}

func (s *Service) interruptStopped(ctx context.Context, id string) error {
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "UPDATE executions SET state=?,finished_at=? WHERE sandbox_id=? AND state=?", ExecutionInterrupted, s.now().UTC().Format(time.RFC3339Nano), id, ExecutionRunning)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM operations WHERE id=? AND phase='exec'", id)
	if err != nil {
		return err
	}
	return tx.Commit()
}
