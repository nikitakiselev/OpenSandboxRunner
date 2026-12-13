package snx

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/lxc/incus/client"
	"github.com/lxc/incus/shared/api"
)

var (
	errExecFailed    = errors.New("Incus failed to execute command")
	errExecUncertain = errors.New("Incus submission not confirmed")
)

type incusHandle struct {
	id   string
	wait func() (int, error)
}

func (h incusHandle) ID() string         { return h.id }
func (h incusHandle) Wait() (int, error) { return h.wait() }

func processResult(op api.Operation, waitErr error) (int, error) {
	if op.StatusCode == api.Failure {
		return 0, fmt.Errorf("%w: %s", errExecFailed, op.Err)
	}
	if waitErr != nil {
		return 0, waitErr
	}
	code, ok := op.Metadata["return"].(float64)
	if op.StatusCode != api.Success || !ok {
		return 0, errors.New("unconfirmed Incus exit status")
	}
	return int(code), nil
}

func (h *IncusHost) Run(ctx context.Context, id string, p Process) (Handle, error) {
	client, err := h.connect(ctx)
	if err != nil {
		return nil, hostError(id, err)
	}
	i, _, err := client.GetInstance(id)
	if err != nil || !owned(i, id) {
		client.Disconnect()
		if err != nil {
			if api.StatusErrorCheck(err, 400, 403, 404) {
				return nil, err
			}
			return nil, hostError(id, err)
		}
		return nil, errors.New("instance ownership mismatch")
	}
	if p.Stdin == nil {
		p.Stdin = strings.NewReader("")
	}
	done := make(chan bool)
	op, err := client.ExecInstance(id, api.InstanceExecPost{Command: p.Argv, Cwd: p.Dir, Environment: p.Env, WaitForWS: true},
		&incus.InstanceExecArgs{Stdin: p.Stdin, Stdout: p.Stdout, Stderr: p.Stderr, DataDone: done})
	if err != nil {
		client.Disconnect()
		// ExecInstance also establishes the websockets. A transport failure
		// here may be *after* Incus accepted the process.
		if api.StatusErrorCheck(err, 400, 403, 409) {
			return nil, err
		}
		return nil, errors.Join(errExecUncertain, err)
	}
	return incusHandle{id: op.Get().ID, wait: func() (int, error) {
		defer client.Disconnect()
		err := op.WaitContext(ctx)
		result := op.Get()
		if err != nil && !result.StatusCode.IsFinal() {
			return 0, err
		}
		select {
		case <-done:
			return processResult(result, err)
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}}, nil
}

func (h *IncusHost) Observe(ctx context.Context, id, op string) (Handle, error) {
	client, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	current, _, err := client.GetOperation(op)
	if err != nil {
		client.Disconnect()
		return nil, err
	}
	return incusHandle{id: op, wait: func() (int, error) {
		defer client.Disconnect()
		if current.StatusCode.IsFinal() {
			return processResult(*current, nil)
		}
		result, _, err := client.GetOperationWait(op, -1)
		if err != nil {
			return 0, err
		}
		return processResult(*result, nil)
	}}, nil
}
