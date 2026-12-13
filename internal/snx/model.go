package snx

import (
	"errors"
	"time"
)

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

type PublishInput struct {
	Name     string `json:"name,omitempty"`
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`
	HostPort int    `json:"host_port,omitempty"`
}

type CreateInput struct {
	Template string         `json:"template"`
	Name     *string        `json:"name,omitempty"`
	CPU      *int64         `json:"cpu,omitempty"`
	RAM      *string        `json:"ram,omitempty"`
	Disk     *string        `json:"disk,omitempty"`
	GPU      *bool          `json:"gpu,omitempty"`
	TTL      *string        `json:"ttl,omitempty"`
	Publish  []PublishInput `json:"publish,omitempty"`
}

type Limits struct {
	CPU  int64  `json:"cpu"`
	RAM  string `json:"ram"`
	Disk string `json:"disk"`
	GPU  bool   `json:"gpu"`
	TTL  string `json:"ttl"`
}

type Workspace struct {
	Hooks        map[string]string `json:"hooks"`
	State        WorkspaceState    `json:"state"`
	RequestedSHA string            `json:"requested_sha"`
	ActiveSHA    string            `json:"active_sha"`
	Phase        string            `json:"phase"`
	UpdatedAt    time.Time         `json:"updated_at"`
	Error        string            `json:"error,omitempty"`
}

type Sandbox struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Template    string `json:"template"`
	Fingerprint string `json:"fingerprint"`
	Limits
	State     SandboxState `json:"state"`
	Workspace Workspace    `json:"workspace"`
	CreatedAt time.Time    `json:"created_at"`
	ExpiresAt *time.Time   `json:"expires_at"`
	Error     string       `json:"error,omitempty"`
	GitURL    string       `json:"git_url"`
}

type Image struct {
	Aliases     []string          `json:"aliases"`
	Fingerprint string            `json:"fingerprint"`
	Properties  map[string]string `json:"properties"`
}

type Info struct {
	Capacity Capacity `json:"capacity"`
	CPU      int64    `json:"cpu"`
	GPUs     []string `json:"gpus"`
	Defaults Limits   `json:"defaults"`
	Version  string   `json:"version"`
	Count    int      `json:"count"`
}
