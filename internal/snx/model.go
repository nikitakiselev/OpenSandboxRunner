package snx

import "errors"

type SandboxState string

const (
	Creating SandboxState = "creating"
	Running  SandboxState = "running"
	Stopping SandboxState = "stopping"
	Stopped  SandboxState = "stopped"
	Starting SandboxState = "starting"
	Deleting SandboxState = "deleting"
	Failed   SandboxState = "failed"
)

type WorkspaceState string

const (
	WorkspaceEmpty        WorkspaceState = "empty"
	WorkspacePreparing    WorkspaceState = "preparing"
	WorkspaceInitializing WorkspaceState = "initializing"
	WorkspaceReady        WorkspaceState = "ready"
	WorkspaceFailed       WorkspaceState = "failed"
)

type ExecutionState string

const (
	ExecutionRunning     ExecutionState = "running"
	ExecutionCompleted   ExecutionState = "completed"
	ExecutionFailed      ExecutionState = "failed"
	ExecutionInterrupted ExecutionState = "interrupted"
)

type Reservation struct {
	ID, Name       string
	CPU, RAM, Disk int64
}

// Capacity uses bytes. For a shared pool, PoolTotal is the actual backing
// filesystem capacity, not the sum of the advertised logical quotas.
type Capacity struct {
	RAMTotal  int64 `json:"ram_total"`
	RAMFree   int64 `json:"ram_free"`
	PoolTotal int64 `json:"pool_total"`
	PoolFree  int64 `json:"pool_free"`
	HostFree  int64 `json:"host_free"`
	KeepRAM   int64 `json:"keep_ram"`
	KeepDisk  int64 `json:"keep_disk"`
}

var (
	ErrResources = errors.New("insufficient resources")
	ErrBusy      = errors.New("sandbox busy")
	ErrNotFound  = errors.New("sandbox not found")
)

type Fault struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
	ID      string         `json:"id,omitempty"`
	cause   error
}

func (f *Fault) Error() string { return f.Message }
func (f *Fault) Unwrap() error { return f.cause }

func fault(code, id string, cause error) *Fault {
	return &Fault{Code: code, ID: id, Message: cause.Error(), Details: map[string]any{}, cause: cause}
}
