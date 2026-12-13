package snx

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Command struct {
	Command string            `json:"command"`
	Workdir string            `json:"workdir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Sync    *bool             `json:"sync,omitempty"`
}

type Execution struct {
	ID         string         `json:"id"`
	SandboxID  string         `json:"sandbox_id"`
	Command    string         `json:"command"`
	State      ExecutionState `json:"state"`
	ExitCode   *int           `json:"exit_code,omitempty"`
	StartedAt  time.Time      `json:"started_at"`
	FinishedAt *time.Time     `json:"finished_at,omitempty"`
}

type Event struct {
	Type      string         `json:"type"`
	ID        string         `json:"id,omitempty"`
	Cursor    int64          `json:"cursor"`
	Data      string         `json:"data,omitempty"`
	State     ExecutionState `json:"state,omitempty"`
	ExitCode  *int           `json:"exit_code,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
}

type Page struct {
	Execution  Execution `json:"execution"`
	Chunks     []Event   `json:"chunks"`
	NextCursor int64     `json:"next_cursor"`
	Truncated  bool      `json:"truncated"`
}

type execProgress struct {
	submitted, drained chan struct{}
	stdout, stderr     journalWriter
}

func newExecProgress(db *Store, eid string) *execProgress {
	return &execProgress{
		submitted: make(chan struct{}), drained: make(chan struct{}),
		stdout: journalWriter{db: db, eid: eid, stream: "stdout"},
		stderr: journalWriter{db: db, eid: eid, stream: "stderr"},
	}
}

func (p *execProgress) seal() {
	p.stdout.seal()
	p.stderr.seal()
}

func (s *Service) Exec(ctx context.Context, id string, in Command) (Execution, error) {
	if strings.TrimSpace(in.Command) == "" {
		return Execution{}, fault("invalid_request", id, errors.New("command required"))
	}
	if in.Workdir == "" {
		in.Workdir = "/workspace"
	}
	if in.Env == nil {
		in.Env = map[string]string{}
	}
	e := Execution{ID: "exec-" + newToken(), SandboxID: id, Command: in.Command, State: ExecutionRunning, StartedAt: s.now().UTC()}
	progress := newExecProgress(s.db, e.ID)
	s.activeExec.Store(e.ID, progress)
	defer close(progress.submitted)
	if err := s.reserveOperation(ctx, id, "exec", e.ID, &e); err != nil {
		s.activeExec.Delete(e.ID)
		return Execution{}, err
	}

	ctx = s.daemon
	p := Process{Argv: []string{"/bin/sh", "-c", in.Command}, Dir: in.Workdir, Env: in.Env,
		Stdout: &progress.stdout, Stderr: &progress.stderr}
	h, err := s.host.Run(ctx, id, p)
	if err != nil {
		defer s.activeExec.Delete(e.ID)
		defer close(progress.drained)
		progress.seal()
		e.State = ExecutionFailed
		if errors.Is(err, errExecUncertain) {
			e.State = ExecutionInterrupted
		}
		e.FinishedAt = new(s.now().UTC())
		journalErr := s.finishExec(e.ID, e.State, nil, *e.FinishedAt)
		var failure *Fault
		if e.State == ExecutionFailed && errors.As(err, &failure) && failure.Code == "incus_unavailable" {
			f := fault(failure.Code, e.ID, errors.Join(err, journalErr))
			f.Details["sandbox_id"] = id
			return e, f
		}
		return e, journalErr
	}
	err = s.recordHandle(ctx, e.ID, h.ID())
	// Even when persistence fails, drain and observe the accepted operation.
	go func() {
		defer s.activeExec.Delete(e.ID)
		defer close(progress.drained)
		s.waitExec(id, e.ID, h, progress)
	}()
	return e, err
}

func (s *Service) recordHandle(ctx context.Context, eid, op string) error {
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE operations SET incus_id=? WHERE owner=?", op, eid); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE executions SET incus_id=? WHERE id=?", op, eid); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) waitExec(id, eid string, h Handle, progress *execProgress) {
	code, err := h.Wait()
	if progress != nil {
		progress.seal()
	}
	state := ExecutionCompleted
	var exit *int
	switch {
	case err == nil:
		exit = &code
	case errors.Is(err, errExecFailed):
		state = ExecutionFailed
	default:
		state = ExecutionInterrupted
	}
	if state == ExecutionInterrupted && progress != nil && s.daemon.Err() == nil {
		if err := s.observeExec(s.daemon, id, eid, h.ID()); err != nil {
			slog.Error("observe execution", "id", eid, "error", err)
		}
		return
	}
	if err := s.finishExec(eid, state, exit, s.now().UTC()); err != nil {
		slog.Error("finish execution", "id", eid, "error", err)
	}
}

func (s *Service) finishExec(eid string, state ExecutionState, code *int, at time.Time) error {
	tx, err := s.db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Power-off may have already detached this owner. An old observer
	// cannot change the result or unlock a later execution.
	_, err = tx.Exec(`UPDATE executions SET state=?,exit_code=?,finished_at=?,truncated=truncated OR ?
 WHERE id=? AND EXISTS(SELECT 1 FROM operations WHERE owner=? AND phase='exec')`, state, code, at.Format(time.RFC3339Nano), state == ExecutionInterrupted, eid, eid)
	if err != nil {
		return err
	}
	if state != ExecutionInterrupted {
		if _, err = tx.Exec("DELETE FROM operations WHERE owner=? AND phase='exec'", eid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) observeExec(ctx context.Context, id, eid, op string) error {
	// Operation metadata can recover a result but cannot replay missed output.
	if _, err := s.db.sql.ExecContext(ctx, "UPDATE executions SET truncated=1 WHERE id=? AND state=?", eid, ExecutionRunning); err != nil {
		return err
	}
	if op == "" {
		return s.finishExec(eid, ExecutionInterrupted, nil, s.now().UTC())
	}
	// Keep the claim while looking up and waiting for the operation. Neither
	// Incus call should hold up startup or end when a recovery pass returns.
	if _, live := s.observers.LoadOrStore(eid, struct{}{}); live {
		return nil
	}
	go func() {
		defer s.observers.Delete(eid)
		if h, err := s.host.Observe(s.daemon, id, op); err == nil {
			s.waitExec(id, eid, h, nil)
			return
		}
		// A missing operation does not prove that the process is gone.
		if err := s.finishExec(eid, ExecutionInterrupted, nil, s.now().UTC()); err != nil {
			slog.Error("interrupt execution", "id", eid, "error", err)
		}
	}()
	return nil
}

// RecoverExec runs before accepting requests. Never re-submit a command.
func (s *Service) RecoverExec(ctx context.Context) error {
	rows, err := s.db.sql.QueryContext(ctx, "SELECT id,owner,incus_id FROM operations WHERE phase='exec'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, eid, op string
		if err := rows.Scan(&id, &eid, &op); err != nil {
			return err
		}
		if err := s.observeExec(ctx, id, eid, op); err != nil {
			return err
		}
	}
	return rows.Err()
}

const outputLimit = 1 << 20

type journalWriter struct {
	db          *Store
	eid, stream string
	mu          sync.Mutex
	sealed      bool
	pending     []byte
}

// Cursor 1 identifies the execution. Output cursors count bytes across
// both pipes, so trimming the head never renumbers an existing event.
func (w *journalWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return 0, io.ErrClosedPipe
	}
	n := len(b)
	if len(w.pending) > 0 {
		b = append(w.pending, b...)
		w.pending = nil
	}
	for len(b) > 0 {
		size := min(len(b), 32<<10)
		// A rune can straddle either a websocket write or a journal chunk.
		// Keep only a possibly incomplete suffix, independently per pipe.
		start := size - 1
		for start > 0 && size-start < utf8.UTFMax && !utf8.RuneStart(b[start]) {
			start--
		}
		if !utf8.FullRune(b[start:size]) {
			size = start
		}
		if size == 0 {
			w.pending = append([]byte(nil), b...)
			break
		}
		if err := w.appendChunk(b[:size]); err != nil {
			return max(0, n-len(b)), err
		}
		b = b[size:]
	}
	return n, nil
}

func (w *journalWriter) seal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sealed = true
	if len(w.pending) > 0 {
		// Preserve malformed output and its byte cursor at end of stream.
		if err := w.appendChunk(w.pending); err != nil {
			slog.Error("flush execution output", "id", w.eid, "error", err)
		}
	}
}

func (w *journalWriter) appendChunk(b []byte) error {
	tx, err := w.db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// BEGIN IMMEDIATE serializes this check and the write with terminal
	// updates, including forced closure after a drain timeout.
	var cursor int64
	err = tx.QueryRow(`SELECT coalesce((SELECT max(cursor) FROM chunks WHERE exec_id=?),1)
  FROM executions WHERE id=? AND state=?`, w.eid, w.eid, ExecutionRunning).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return io.ErrClosedPipe
	}
	if err != nil {
		return err
	}
	cursor += int64(len(b))
	if _, err = tx.Exec("INSERT INTO chunks VALUES(?,?,?,?)", w.eid, cursor, w.stream, b); err != nil {
		return err
	}
	if cutoff := cursor - outputLimit; cutoff > 1 {
		if _, err = tx.Exec("DELETE FROM chunks WHERE exec_id=? AND cursor<=?", w.eid, cutoff); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE chunks SET data=substr(data,-(cursor-?)) WHERE exec_id=?
   AND cursor=(SELECT min(cursor) FROM chunks WHERE exec_id=?)`, cutoff, w.eid, w.eid); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE executions SET truncated=1 WHERE id=?", w.eid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) Execution(ctx context.Context, id, eid string, cursor int64) (Page, error) {
	if cursor < 0 {
		return Page{}, fault("invalid_request", id, errors.New("negative cursor"))
	}
	p := Page{Chunks: []Event{}, NextCursor: cursor}
	e := &p.Execution
	e.SandboxID, e.ID = id, eid
	var start string
	var end *string
	err := s.db.sql.QueryRowContext(ctx, `SELECT state,command,exit_code,started_at,finished_at,truncated FROM executions
 WHERE sandbox_id=? AND id=?`, id, eid).Scan(&e.State, &e.Command, &e.ExitCode, &start, &end, &p.Truncated)
	if errors.Is(err, sql.ErrNoRows) {
		return Page{}, fault("not_found", eid, ErrNotFound)
	}
	if err != nil {
		return Page{}, err
	}
	if e.StartedAt, err = time.Parse(time.RFC3339Nano, start); err != nil {
		return Page{}, err
	}
	if end != nil {
		at, err := time.Parse(time.RFC3339Nano, *end)
		if err != nil {
			return Page{}, err
		}
		e.FinishedAt = &at
	}
	rows, err := s.db.sql.QueryContext(ctx, "SELECT cursor,stream,data FROM chunks WHERE exec_id=? AND cursor>? ORDER BY cursor", eid, cursor)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.Cursor, &event.Type, &event.Data); err != nil {
			return Page{}, err
		}
		if event.Cursor-int64(len(event.Data)) > max(1, p.NextCursor) {
			p.Truncated = true
		}
		if p.Truncated && len(p.Chunks) == 0 {
			// The byte retention limit can trim the middle of a rune.
			for len(event.Data) > 0 && !utf8.RuneStart(event.Data[0]) {
				event.Data = event.Data[1:]
			}
		}
		p.NextCursor = event.Cursor
		if event.Data != "" {
			p.Chunks = append(p.Chunks, event)
		}
	}
	return p, rows.Err()
}

// Replay and tail the same durable cursor. No SQLite reader or process
// writer is held while a subscriber is blocked sending to its client.
func (s *Service) Watch(ctx context.Context, id, eid string) (<-chan Event, error) {
	p, err := s.Execution(ctx, id, eid, 0)
	if err != nil {
		return nil, err
	}
	out := make(chan Event)
	go func() {
		defer close(out)
		send := func(e Event) bool {
			select {
			case out <- e:
				return true
			case <-ctx.Done():
				return false
			case <-s.daemon.Done():
				return false
			}
		}
		if !send(Event{Type: "id", ID: eid, Cursor: 1}) {
			return
		}
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			for _, event := range p.Chunks {
				if !send(event) {
					return
				}
			}
			if p.Execution.State != ExecutionRunning {
				send(Event{Type: "exit", Cursor: max(1, p.NextCursor) + 1, State: p.Execution.State, ExitCode: p.Execution.ExitCode, Truncated: p.Truncated})
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-s.daemon.Done():
				return
			case <-ticker.C:
			}
			p, err = s.Execution(ctx, id, eid, p.NextCursor)
			if err != nil {
				return
			}
		}
	}()
	return out, nil
}
