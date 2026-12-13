package snx

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

type Store struct {
	sql *sql.DB
	now func() time.Time
}

func Open(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: abs}
	// Apply settings to every connection. BeginTx acquires the writer lock
	// with BEGIN IMMEDIATE before reading the current reservations.
	db, err := sql.Open("sqlite", uri.String()+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	if err = initSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{sql: db, now: time.Now}, nil
}

func initSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schema); err != nil {
		return err
	}
	var dynamic bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('ports') WHERE name='dynamic')").Scan(&dynamic); err != nil {
		return err
	}
	if !dynamic {
		if _, err = tx.Exec("ALTER TABLE ports ADD COLUMN dynamic INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	var pendingTree bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('workspace') WHERE name='pending_tree')").Scan(&pendingTree); err != nil {
		return err
	}
	if !pendingTree {
		if _, err = tx.Exec("ALTER TABLE workspace ADD COLUMN pending_tree TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.sql.Close() }

func (s *Store) Reserve(ctx context.Context, r Reservation, c Capacity) error {
	return s.reserve(ctx, r, c, nil)
}

// Persist creation metadata in the same transaction as the reservation.
// A non-nil creation cannot accidentally restart an existing ID.
func (s *Store) reserve(ctx context.Context, r Reservation, c Capacity, create *Sandbox) error {
	tx, err := s.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var state SandboxState
	err = tx.QueryRowContext(ctx, "SELECT state,cpu,ram FROM sandboxes WHERE id=?", r.ID).Scan(&state, &r.CPU, &r.RAM)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if r.ID == "" || r.Name == "" || r.RAM <= 0 || r.CPU <= 0 || r.Disk <= 0 {
			return fault("invalid_request", r.ID, errors.New("invalid reservation"))
		}
		var conflict bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM retired_ids WHERE id=?)
 OR EXISTS(SELECT 1 FROM sandboxes WHERE name=?)`, r.ID, r.Name).Scan(&conflict)
		if err != nil {
			return err
		}
		if conflict {
			return fault("conflict", r.ID, errors.New("sandbox ID or name unavailable"))
		}
	case err != nil:
		return err
	case create != nil || state != Stopped:
		return fault("busy", r.ID, ErrBusy)
	default:
		// The stopped sandbox already holds its disk quota.
		r.Disk = 0
	}

	var ram, disk int64
	err = tx.QueryRowContext(ctx, `SELECT coalesce(sum(reserved_ram),0),coalesce(sum(reserved_disk),0) FROM sandboxes`).Scan(&ram, &disk)
	if err != nil {
		return err
	}
	availableRAM := max(0, min(c.RAMTotal-ram, c.RAMFree)-c.KeepRAM)
	availableDisk := max(0, min(c.PoolTotal-disk, c.PoolFree, c.HostFree)-c.KeepDisk)
	if r.RAM > availableRAM || r.Disk > availableDisk {
		f := fault("insufficient_resources", r.ID, ErrResources)
		f.Details["requested"] = map[string]int64{"ram": r.RAM, "disk": r.Disk}
		f.Details["available"] = map[string]int64{"ram": availableRAM, "disk": availableDisk}
		return f
	}
	if state == Stopped {
		_, err = tx.ExecContext(ctx, `UPDATE sandboxes SET state=?,reserved_cpu=cpu,reserved_ram=ram WHERE id=?`, Starting, r.ID)
	} else {
		now := s.now().UTC().Format(time.RFC3339Nano)
		var expires *string
		fingerprint, config := "", "{}"
		if create != nil {
			now = create.CreatedAt.Format(time.RFC3339Nano)
			fingerprint = create.Fingerprint
			if create.ExpiresAt != nil {
				expires = new(create.ExpiresAt.Format(time.RFC3339Nano))
			}
			raw, err := json.Marshal(sandboxConfig{create.Template, create.Limits})
			if err != nil {
				return err
			}
			config = string(raw)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sandboxes
 (id,name,state,cpu,ram,reserved_cpu,reserved_ram,reserved_disk,created_at,fingerprint,config,expires_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, r.ID, r.Name, Creating, r.CPU, r.RAM, r.CPU, r.RAM, r.Disk, now, fingerprint, config, expires)
		if err == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO workspace(id,updated_at) VALUES(?,?)", r.ID, now)
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Stopped(id string) error {
	res, err := s.sql.Exec("UPDATE sandboxes SET state=?,reserved_cpu=0,reserved_ram=0 WHERE id=?", Stopped, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return fault("not_found", id, ErrNotFound)
	}
	return err
}
