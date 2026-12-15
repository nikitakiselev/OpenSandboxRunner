package snx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"syscall"
	"time"
)

func (s *Service) hook(ctx context.Context, id, name, sha, dir string) error {
	state := WorkspacePreparing
	if name == "post-init" {
		state = WorkspaceInitializing
	}
	if err := s.phase(ctx, id, name, state, sha, "", nil); err != nil {
		return err
	}
	const script = `hook=/etc/snx/hooks/$0
if [ -f "$hook" ] && [ -x "$hook" ]; then exec "$hook"; fi
if [ -e "$hook" ] || [ -L "$hook" ]; then
 printf 'hook is not executable: %s\n' "$hook" >&2
 exit 126
fi`
	if err := s.workspaceCommand(ctx, id, name, dir, sha, script); err != nil {
		return s.phase(ctx, id, name, WorkspaceFailed, sha, "", err)
	}
	return nil
}

// The surrounding operation owns the claim throughout all checkout steps.
// Each subprocess gets its own T3 journal, never a second claim. Leave the
// operation fenced at workspace-run when process termination is uncertain.
func (s *Service) workspaceCommand(ctx context.Context, id, name, dir, sha, script string, args ...string) error {
	owner, ok := ctx.Value(workspaceOwner{}).(string)
	if !ok {
		return fault("busy", id, ErrBusy)
	}
	eid := "ws-" + newToken()
	isHook := strings.HasPrefix(name, "post-")
	if isHook {
		eid = "hook-" + newToken()
	}
	env := map[string]string{"LC_ALL": "C"}
	if isHook {
		env = map[string]string{"SNX_ID": id, "SNX_WORKSPACE": dir}
		if sha != "" {
			ports, err := s.ports(ctx, id)
			if err != nil {
				return fmt.Errorf("read hook publications: %w", err)
			}
			active := slices.DeleteFunc(ports, func(p Port) bool { return p.State != PortActive })
			data, err := json.Marshal(active)
			if err != nil {
				return fmt.Errorf("encode hook publications: %w", err)
			}
			env["SNX_PORTS_JSON"] = string(data)
			env["SNX_SHA"] = sha
		}
	}
	progress := newExecProgress(s.db, eid)
	s.activeExec.Store(owner, progress)
	defer s.activeExec.Delete(owner)
	defer close(progress.drained)
	if err := s.beginStep(ctx, id, owner, eid, name); err != nil {
		close(progress.submitted)
		return err
	}
	p := Process{Dir: dir, Env: env, Argv: append([]string{"/bin/sh", "-ec", script, name}, args...),
		Stdout: &progress.stdout, Stderr: &progress.stderr}
	h, err := s.host.Run(s.daemon, id, p)
	close(progress.submitted)
	uncertain := errors.Is(err, errExecUncertain)
	var code *int
	var recordErr error
	if err == nil {
		recordErr = s.recordHandle(context.WithoutCancel(ctx), eid, h.ID())
		var exit int
		exit, err = h.Wait()
		uncertain = err != nil && !errors.Is(err, errExecFailed)
		if err == nil {
			code = &exit
		}
	}
	progress.seal()
	state := ExecutionCompleted
	if uncertain {
		state = ExecutionInterrupted
		err = fmt.Errorf("unknown outcome; stop/start before retry: %w", err)
	} else if err != nil {
		state = ExecutionFailed
	} else if *code != 0 {
		err = fmt.Errorf("exit %d", *code)
	}
	if recordErr != nil {
		// Wait still confirms the outcome even if the operation ID was lost.
		slog.Error("record workspace process", "id", eid, "error", recordErr)
	}
	journalErr := s.finishStep(id, owner, eid, state, code)
	if journalErr == nil && name == "check-tree" && code != nil && *code == 44 {
		return errTreeGone
	}
	err = errors.Join(err, journalErr)
	if err == nil {
		return nil
	}
	page, _ := s.Execution(context.WithoutCancel(ctx), id, eid, 0)
	var stderr strings.Builder
	for _, chunk := range page.Chunks {
		if chunk.Type == "stderr" {
			stderr.WriteString(chunk.Data)
		}
	}
	msg := strings.TrimSpace(stderr.String())
	detail := msg[max(0, len(msg)-1024):]
	if detail != "" {
		detail = ": " + detail
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || strings.Contains(msg, "No space left on device") || strings.Contains(msg, "Disk quota exceeded") {
		detail += "; stop/start to free superseded worktrees"
	}
	return fmt.Errorf("%s (%s): %w%s", name, eid, err, detail)
}

func (s *Service) beginStep(ctx context.Context, id, owner, eid, name string) error {
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE operations SET phase='workspace-run' WHERE id=? AND owner=? AND phase='workspace'
 AND EXISTS(SELECT 1 FROM sandboxes WHERE id=? AND state='running')`, id, owner, id)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO executions(id,sandbox_id,command,state,started_at) VALUES(?,?,?,'running',?)`, eid, id, name, s.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) finishStep(id, owner, eid string, state ExecutionState, code *int) error {
	tx, err := s.db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE executions SET state=?,exit_code=?,finished_at=?,truncated=truncated OR ? WHERE id=? AND state='running'`, state, code, s.now().UTC().Format(time.RFC3339Nano), state == ExecutionInterrupted, eid)
	if err != nil {
		return err
	}
	// Never make a successful one-shot hook retryable after a crash. Publish
	// its result and the workspace transition in the same journal transaction.
	if state == ExecutionCompleted && code != nil && *code == 0 {
		if _, err = tx.Exec(`UPDATE workspace SET
   state=CASE phase WHEN 'post-init' THEN 'ready' ELSE 'empty' END,
   init_ok=init_ok OR phase='post-init',phase='',error='',updated_at=?
   WHERE id=? AND phase IN ('post-init','post-create') AND
   EXISTS(SELECT 1 FROM operations WHERE id=? AND owner=? AND phase='workspace-run') AND
   EXISTS(SELECT 1 FROM executions WHERE id=? AND command=workspace.phase AND exit_code=0)`,
			s.now().UTC().Format(time.RFC3339Nano), id, id, owner, eid); err != nil {
			return err
		}
	}
	if state != ExecutionInterrupted {
		if _, err = tx.Exec("UPDATE operations SET phase='workspace' WHERE id=? AND owner=?", id, owner); err != nil {
			return err
		}
	}
	return tx.Commit()
}
