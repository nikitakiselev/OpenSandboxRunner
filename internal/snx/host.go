package snx

import (
	"context"
	"io"
)

type Instance struct {
	ID, Name string
	Managed  bool
	State    SandboxState
}

type Process struct {
	Argv           []string
	Dir            string
	Env            map[string]string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

type Handle interface {
	ID() string
	Wait() (int, error)
}

type Host interface {
	InstallFileHelper(context.Context, string) error
	Upload(id, path string, src io.Reader) error
	Download(id, path string, dst io.Writer) error
	Run(context.Context, string, Process) (Handle, error)
	Observe(context.Context, string, string) (Handle, error)
	PruneTrees(context.Context, string) error
	Inventory(context.Context) (Info, []Image, error)
	// Provision starts the new instance and initializes its empty workspace.
	Provision(context.Context, Sandbox) error
	// Power only returns nil after confirming the requested state.
	Power(context.Context, Sandbox, bool) error
	Probe(context.Context, string) error
	// Proxy changes one tracked device. Removing an absent device or instance succeeds.
	Proxy(context.Context, string, Port, bool) error
	Instances(context.Context) ([]Instance, error)
	// Destroy must check ownership, and succeeds for absent instances.
	Destroy(context.Context, string) error
}
