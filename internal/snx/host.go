package snx

import "context"

type Instance struct {
	ID, Name string
	Managed  bool
	State    SandboxState
}

type Host interface {
	Inventory(context.Context) (Info, []Image, error)
	// Provision starts the new instance and initializes its empty workspace.
	Provision(context.Context, Sandbox) error
	// Power only returns nil after confirming the requested state.
	Power(context.Context, Sandbox, bool) error
	Probe(context.Context, string) error
	Instances(context.Context) ([]Instance, error)
	// Destroy must check ownership, and succeeds for absent instances.
	Destroy(context.Context, string) error
}
