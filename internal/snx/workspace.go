package snx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Each worker keeps the original claim token. An observer returning after a
// forced stop/start cannot submit another step or complete a later delivery.
type workspaceOwner struct{}

func (s *Service) admitBootstrap(ctx context.Context, id, owner string) error {
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO operations(id,owner,phase) VALUES(?,?,'workspace')", id, owner); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE workspace SET phase='bootstrap',state='preparing' WHERE id=?", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE sandboxes SET state='running' WHERE id=? AND state='creating'", id); err != nil {
		return err
	}
	return tx.Commit()
}

const bootstrapScript = `
test "$(readlink /workspace)" = /var/lib/snx/trees/empty
git init -q --bare --initial-branch=main /var/lib/snx/repo.git
`

func (s *Service) bootstrap(ctx context.Context, id string) error {
	if err := s.phase(ctx, id, "bootstrap", WorkspacePreparing, "", "", nil); err != nil {
		return err
	}
	if err := s.workspaceCommand(ctx, id, "bootstrap", "/", "", bootstrapScript); err != nil {
		return s.phase(ctx, id, "bootstrap", WorkspaceFailed, "", "", err)
	}
	return s.hook(ctx, id, "post-create", "", "/workspace")
}

// The index can be changed by the image hook. Check it independently, then
// use a fresh index for disk verification so skip-worktree and cached stat
// information cannot hide modifications.
const verifyScript = `
test "$(git rev-parse --verify HEAD)" = "$1"
git diff-index --cached --quiet --ignore-submodules=none "$1" --
modules=$(git submodule status --recursive)
if printf '%s\n' "$modules" | grep -q '^[+U-]'; then
 printf 'wrong or missing submodule: %s\n' "$modules" >&2
 exit 1
fi
export GIT_INDEX_FILE="$(git rev-parse --absolute-git-dir)/snx-verify"
trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git read-tree "$1"
git -c core.fileMode=true -c core.symlinks=true diff --quiet --ignore-submodules=untracked "$1" --
`

const checkoutScript = `git --git-dir=/var/lib/snx/repo.git worktree add --detach "$2" "$1"`
const activateScript = `
ln -sT "$2" "/.snx-$3"
mv -Tf "/.snx-$3" /workspace
`

var fullSHA = regexp.MustCompile("^[0-9a-f]{40}$")

func (s *Service) prepare(ctx context.Context, id, sha, owner string) error {
	res, err := s.db.sql.ExecContext(ctx, `UPDATE operations SET phase='workspace'
 WHERE id=? AND owner=? AND phase IN ('prepare','receive')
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
	ctx = context.WithValue(ctx, workspaceOwner{}, owner)
	return s.checkout(ctx, id, sha, "")
}

var errTreeGone = errors.New("prepared worktree missing")

// A failed verify or rename leaves the successful post-checkout hook's
// tree available for retry. A confirmed stop can have pruned it.
func (s *Service) resumeCheckout(ctx context.Context, id string, w Workspace) error {
	sha := w.RequestedSHA
	var dir string
	if err := s.db.sql.QueryRowContext(ctx, "SELECT pending_tree FROM workspace WHERE id=? AND requested_sha=?", id, sha).Scan(&dir); err != nil {
		return err
	}
	if dir != "" {
		const check = `if [ ! -e "$1" ] && [ ! -L "$1" ]; then exit 44; fi
test -d "$1" && test ! -L "$1"`
		err := s.workspaceCommand(ctx, id, "check-tree", "/", sha, check, dir)
		if errors.Is(err, errTreeGone) {
			dir = ""
		} else if err != nil {
			return s.phase(ctx, id, w.Phase, WorkspaceFailed, sha, dir, err)
		}
	}
	return s.checkout(ctx, id, sha, dir)
}

func (s *Service) checkout(ctx context.Context, id, sha, dir string) error {
	if !fullSHA.MatchString(sha) {
		return fault("invalid_request", id, errors.New("full commit SHA required"))
	}
	step := func(name, cwd, script string) error {
		if err := s.phase(ctx, id, name, WorkspacePreparing, sha, dir, nil); err != nil {
			return err
		}
		if err := s.workspaceCommand(ctx, id, name, cwd, sha, script, sha, dir, newToken()); err != nil {
			return s.phase(ctx, id, name, WorkspaceFailed, sha, dir, err)
		}
		return nil
	}
	if dir == "" {
		dir = "/var/lib/snx/trees/snx-" + newToken()
		if err := step("checkout", "/", checkoutScript); err != nil {
			return err
		}
		if err := s.hook(ctx, id, "post-checkout", sha, dir); err != nil {
			return err
		}
	}
	// The candidate can change between attempts, so always verify before rename.
	if err := step("verify", dir, verifyScript); err != nil {
		return err
	}
	if err := step("activate", "/", activateScript); err != nil {
		return err
	}
	var initialized bool
	if err := s.db.sql.QueryRowContext(ctx, "SELECT init_ok FROM workspace WHERE id=?", id).Scan(&initialized); err != nil {
		return err
	}
	if initialized {
		return s.phase(ctx, id, "", WorkspaceReady, sha, "", nil)
	}
	return s.hook(ctx, id, "post-init", sha, "/workspace")
}

func (s *Service) phase(ctx context.Context, id, name string, state WorkspaceState, sha, dir string, cause error) error {
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	// Publish the active SHA before post-init or directly on subsequent
	// deliveries. A failed checkout retains the previous SHA.
	res, err := s.db.sql.ExecContext(context.WithoutCancel(ctx), `UPDATE workspace SET
 state=?,phase=?,requested_sha=?,pending_tree=?,error=?,updated_at=?,
 active_sha=CASE WHEN ? THEN ? ELSE active_sha END
 WHERE id=? AND EXISTS(SELECT 1 FROM operations WHERE id=? AND owner=?)`,
		state, name, sha, dir, msg, s.now().UTC().Format(time.RFC3339Nano),
		state == WorkspaceReady || state == WorkspaceInitializing, sha, id, id, ctx.Value(workspaceOwner{}))
	if err == nil {
		var n int64
		n, err = res.RowsAffected()
		if err == nil && n == 0 {
			err = ErrBusy
		}
	}
	return errors.Join(cause, err)
}

func (s *Service) Retry(ctx context.Context, id string) (Sandbox, error) {
	owner := newToken()
	if err := s.reserveOperation(ctx, id, "workspace", owner, nil); err != nil {
		return Sandbox{}, err
	}
	defer s.releaseOperation(id, owner)
	ctx = context.WithValue(context.WithoutCancel(ctx), workspaceOwner{}, owner)
	b, err := s.Inspect(ctx, id)
	if err != nil {
		return Sandbox{}, err
	}
	w := b.Workspace
	if w.State != WorkspaceFailed {
		return b, fault("conflict", id, errors.New("workspace has no failed phase"))
	}
	switch w.Phase {
	case "bootstrap":
		err = s.bootstrap(ctx, id)
	case "post-create":
		err = s.hook(ctx, id, "post-create", "", "/workspace")
	case "post-init":
		if w.ActiveSHA == "" || w.ActiveSHA != w.RequestedSHA {
			return b, fault("conflict", id, errors.New("active SHA does not match failed init"))
		}
		err = s.hook(ctx, id, "post-init", w.ActiveSHA, "/workspace")
	case "verify", "activate":
		err = s.resumeCheckout(ctx, id, w)
	default:
		err = s.checkout(ctx, id, w.RequestedSHA, "")
	}
	b, readErr := s.Inspect(ctx, id)
	return b, errors.Join(err, readErr)
}

func (s *Service) recoverWorkspace(ctx context.Context, id string) error {
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.interruptWorkspace(ctx, tx, id, false); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) interruptWorkspace(ctx context.Context, tx *sql.Tx, id string, stopped bool) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE executions SET state='interrupted',finished_at=?,truncated=1
 WHERE sandbox_id=? AND state='running' AND (id LIKE 'hook-%' OR id LIKE 'ws-%')`, now, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workspace SET state='failed',updated_at=?,error=phase||' interrupted; explicit retry required'
 WHERE id=? AND state IN ('preparing','initializing') AND (phase IN ('post-init','post-create','post-checkout')
 OR EXISTS(SELECT 1 FROM operations WHERE id=? AND phase IN ('workspace','workspace-run')))`, now, id, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM operations WHERE id=? AND (phase='workspace' OR (phase IN ('workspace-run','prepare') AND ?))`, id, stopped)
	return err
}

func (s *Service) pruneStopped(ctx context.Context, id string) error {
	if err := s.host.PruneTrees(ctx, id); err != nil {
		return s.recordFailure(ctx, id, Stopped, fmt.Errorf("prune workspace: %w", err))
	}
	return nil
}
