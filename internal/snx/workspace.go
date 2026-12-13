package snx

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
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

//go:embed pre-receive
var preReceive string

var bootstrapScript = `
test "$(readlink /workspace)" = /var/lib/snx/trees/empty
git init -q --bare --initial-branch=main /var/lib/snx/repo.git
cd /var/lib/snx/repo.git
git config http.receivepack true
git config receive.denyNonFastForwards true
cat > hooks/pre-receive <<'SNX_HOOK'
` + preReceive + `SNX_HOOK
chmod +x hooks/pre-receive
`

func (s *Service) bootstrap(ctx context.Context, id string) error {
	if err := s.phase(ctx, id, "bootstrap", WorkspacePreparing, "", "", nil); err != nil {
		return err
	}
	if err := s.host.InstallFileHelper(ctx, id); err != nil {
		return s.phase(ctx, id, "bootstrap", WorkspaceFailed, "", "", err)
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
	if err := s.beginPrepare(ctx, id, owner); err != nil {
		return err
	}
	ctx = context.WithValue(ctx, workspaceOwner{}, owner)
	return s.checkout(ctx, id, sha, "")
}

func (s *Service) beginPrepare(ctx context.Context, id, owner string) error {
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
	return nil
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
		// test -e also fails on I/O errors. Require a successful listing
		// of the parent before treating the prepared tree as pruned.
		const check = `if [ -d "$1" ] && [ ! -L "$1" ]; then exit 0; fi
parent=$(dirname "$1")
test -d "$parent"
test ! -L "$parent"
entry=$(find "$parent" -mindepth 1 -maxdepth 1 -name "$(basename "$1")" -print)
if [ -z "$entry" ]; then exit 44; fi
printf 'cannot use prepared tree: %s\n' "$1" >&2
exit 1`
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
	// A different sandbox may have blocked the previous startup pass.
	// Its retry must leave this daemon's delivery alone, even between steps.
	if _, live := s.deliveries.Load(id); live {
		return nil
	}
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
	// beginPrepare owns "workspace" before checkout starts. It is safe to
	// recreate that tree. Only workspace-run may still have a live process.
	if _, err := tx.ExecContext(ctx, `UPDATE workspace SET state='failed',updated_at=?,error=phase||' interrupted; explicit retry required'
 WHERE id=? AND state IN ('preparing','initializing') AND (phase IN ('post-init','post-create','post-checkout')
 OR EXISTS(SELECT 1 FROM operations o WHERE o.id=? AND
 (o.phase='workspace-run' OR (o.phase='workspace' AND workspace.phase!='checkout'))))`, now, id, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM operations WHERE id=? AND (phase IN ('workspace','prepare','receive') OR (phase IN ('workspace-run','upload') AND ?))`, id, stopped)
	return err
}

func (s *Service) pruneStopped(ctx context.Context, id string) error {
	if err := s.host.PruneTrees(ctx, id); err != nil {
		return s.recordFailure(ctx, id, Stopped, fmt.Errorf("prune workspace: %w", err))
	}
	return nil
}

// Reserve delivery before publishing Running. Exec can otherwise slip between
// the transition and reconciliation on Start.
func (s *Service) startDelivery(ctx context.Context, id string) error {
	owner := newToken()
	if _, err := s.db.sql.ExecContext(ctx, "INSERT INTO operations(id,owner,phase) VALUES(?,?,'prepare')", id, owner); err != nil {
		return err
	}
	release := func() { s.releaseOperation(id, owner) }
	return s.deliver(ctx, id, owner, release, true)
}

// A possibly running workspace step or command keeps its reservation
// until process termination is confirmed.
func (s *Service) recoverDelivery(ctx context.Context, id string) error {
	owner, release, err := s.claim(ctx, id, "prepare")
	if errors.Is(err, ErrBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.deliver(ctx, id, owner, release, true)
}

// Journal the new SHA synchronously. Hand off this exact claim to the
// worker; releasing and reacquiring would let commands observe a stale tree.
func (s *Service) deliver(ctx context.Context, id, owner string, release func(), recovering bool) error {
	ctx = context.WithValue(ctx, workspaceOwner{}, owner)
	work, err := s.planDelivery(ctx, id, owner, recovering)
	if err != nil && !recovering {
		work = func(worker context.Context) error { return s.retryReceive(worker, id, owner, err) }
	} else if err != nil || work == nil {
		release()
		return err
	}
	s.deliveries.Store(id, owner)
	go func() {
		defer s.deliveries.CompareAndDelete(id, owner)
		defer release()
		// Startup probes are bounded by the attempt. Only the worker lives
		// past it, including a post-init resumed after an atomic rename.
		worker := context.WithValue(s.daemon, workspaceOwner{}, owner)
		if err := work(worker); err != nil {
			slog.Error("workspace preparation", "id", id, "error", err)
		}
	}()
	return nil
}

// A POST can commit main even when the subsequent exec or SQLite write
// fails. Keep the claim while re-reading the ref. Never retry a hook here.
func (s *Service) retryReceive(ctx context.Context, id, owner string, cause error) error {
	for delay := 100 * time.Millisecond; ; delay = min(delay*2, 5*time.Second) {
		slog.Warn("retry Git reconciliation", "id", id, "error", cause)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		var owned bool
		cause = s.db.sql.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM operations o JOIN sandboxes s ON o.id=s.id
     WHERE o.id=? AND o.owner=? AND o.phase='receive' AND s.state='running')`, id, owner).Scan(&owned)
		if cause != nil {
			continue
		}
		if !owned {
			return nil
		}
		work, err := s.planDelivery(ctx, id, owner, false)
		if err != nil {
			cause = err
			continue
		}
		if work != nil {
			return work(ctx)
		}
		return nil
	}
}

func (s *Service) planDelivery(ctx context.Context, id, owner string, recovering bool) (func(context.Context) error, error) {
	b, err := s.Inspect(ctx, id)
	var work func(context.Context) error
	if err == nil && b.GitURL != "" {
		work, err = s.pendingDelivery(ctx, id, owner, b.Workspace, recovering)
	}
	if err == nil && recovering && b.State == Starting {
		err = s.transition(ctx, id, Starting, Running, "")
	}
	return work, err
}

func (s *Service) pendingDelivery(ctx context.Context, id, owner string, w Workspace, recovering bool) (func(context.Context) error, error) {
	sha, err := s.head(ctx, id)
	if err != nil {
		return nil, err
	}
	if recovering {
		active, err := s.gitSHA(ctx, id, "active", `test -d /workspace
link=$(readlink /workspace)
if [ "$link" != /var/lib/snx/trees/empty ]; then
 test ! -L "$link"
 printf '%s\n' "$link" | grep -Eq '^/var/lib/snx/trees/snx-[a-f0-9]{32}$'
 git -C /workspace rev-parse --verify HEAD
fi`)
		if err != nil {
			return nil, err
		}
		if active != w.ActiveSHA {
			if w.Phase != "activate" || active == "" || active != w.RequestedSHA {
				return nil, fmt.Errorf("unexpected /workspace SHA %q (expected %q)", active, w.ActiveSHA)
			}
			return s.finishActivation(ctx, id, owner, active)
		}
	}
	// A crash after journaling checkout but before launching the worker
	// leaves the same ref queued. Never automatically retry a failed hook.
	queued := w.State == WorkspacePreparing && w.Phase == "checkout"
	if sha == "" || (sha == w.RequestedSHA && !queued) {
		return nil, nil
	}
	if err = s.phase(ctx, id, "checkout", WorkspacePreparing, sha, "", nil); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error { return s.prepare(ctx, id, sha, owner) }, nil
}

// Crash between atomic rename and the SQLite transition. post-init cannot
// have been submitted before its phase was journaled.
func (s *Service) finishActivation(ctx context.Context, id, owner, active string) (func(context.Context) error, error) {
	var initialized bool
	if err := s.db.sql.QueryRowContext(ctx, "SELECT init_ok FROM workspace WHERE id=?", id).Scan(&initialized); err != nil {
		return nil, err
	}
	if initialized {
		return nil, s.phase(ctx, id, "", WorkspaceReady, active, "", nil)
	}
	if err := s.phase(ctx, id, "post-init", WorkspaceInitializing, active, "", nil); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if err := s.beginPrepare(ctx, id, owner); err != nil {
			return err
		}
		return s.hook(ctx, id, "post-init", active, "/workspace")
	}, nil
}
