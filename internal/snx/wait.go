package snx

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func (s *Service) Wait(ctx context.Context, id, sha, timeout string) (Sandbox, error) {
	if sha != "" && !fullSHA.MatchString(sha) {
		return Sandbox{}, fault("invalid_argument", id, errors.New("expected a full lowercase commit SHA"))
	}
	if timeout == "" {
		timeout = "2m"
	}
	d, err := time.ParseDuration(timeout)
	if err != nil || d <= 0 {
		return Sandbox{}, fault("invalid_argument", id, errors.New("timeout must be a positive duration"))
	}
	wait, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	var last Sandbox
	failure := func(code string, cause error) *Fault {
		f := fault(code, id, cause)
		if last.ID != "" {
			f.Details["state"] = last.State
			f.Details["workspace"] = last.Workspace
		}
		return f
	}
	for wait.Err() == nil {
		box, err := s.Inspect(wait, id)
		if wait.Err() != nil {
			break
		}
		if err != nil {
			return Sandbox{}, err
		}
		last = box
		switch box.State {
		case Stopping, Stopped, Deleting, Failed:
			return Sandbox{}, failure("conflict", fmt.Errorf("sandbox is %s", box.State))
		}
		w := box.Workspace
		if w.State == WorkspaceFailed {
			return Sandbox{}, failure("conflict", fmt.Errorf("workspace failed during %s: %s", w.Phase, w.Error))
		}
		if box.State == Running {
			if sha == "" && w.State == WorkspaceEmpty {
				return box, nil
			}
			if w.State == WorkspaceReady && (sha == "" || sha == w.ActiveSHA) {
				return box, nil
			}
		}
		select {
		case <-wait.Done():
		case <-ticker.C:
		}
	}
	if ctx.Err() != nil {
		return Sandbox{}, ctx.Err()
	}
	return Sandbox{}, failure("timeout", fmt.Errorf("sandbox not ready after %s", timeout))
}
