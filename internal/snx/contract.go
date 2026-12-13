package snx

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed openapi.json
var openAPI []byte

type object = map[string]any
type contract struct {
	document   []byte
	operations map[string]*operation
}
type operation struct {
	OperationID, Summary string
	Parameters           []struct {
		Name, In string
		Required bool
		Schema   object
	}
	RequestBody struct {
		Content map[string]struct{ Schema object }
	}
	Responses map[string]struct {
		Content map[string]struct{ Schema object }
	}
	route         string
	input, output object
	validator     *jsonschema.Schema
}

// Only the embedded document is decoded here. Invalid schemas are build errors
// caught by TestContractParity, never supplied by a caller.
func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

func decodeSpec(data []byte, dst any) {
	if err := json.Unmarshal(data, dst); err != nil {
		panic(err)
	}
}

func compileContract(d Limits) *contract {
	var spec object
	decodeSpec(openAPI, &spec)
	schemas := spec["components"].(object)["schemas"].(object)
	create := schemas["Create"].(object)["properties"].(object)
	for k, v := range (object{"cpu": d.CPU, "ram": d.RAM, "disk": d.Disk, "ttl": d.TTL, "gpu": d.GPU}) {
		create[k].(object)["default"] = v
	}
	api := &contract{document: mustJSON(spec), operations: map[string]*operation{}}
	// MCP tools must be self-contained. Resolve all local schema references
	// before adding the path and query parameters to each tool's JSON body.
	var expand func(any) any
	expand = func(v any) any {
		switch node := v.(type) {
		case object:
			if ref, ok := node["$ref"].(string); ok {
				var target any = spec
				for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					target = target.(object)[part]
				}
				if target == nil || len(node) != 1 {
					panic("invalid reference " + ref)
				}
				return expand(target)
			}
			for key, item := range node {
				node[key] = expand(item)
			}
		case []any:
			for j, item := range node {
				node[j] = expand(item)
			}
		}
		return v
	}
	expand(schemas)
	for path, methods := range spec["paths"].(object) {
		for method, raw := range methods.(object) {
			op := &operation{route: strings.ToUpper(method) + " /api/v1" + path}
			decodeSpec(mustJSON(expand(raw)), op)
			op.input = op.RequestBody.Content["application/json"].Schema
			if op.input == nil {
				op.input = object{"type": "object", "properties": object{}, "additionalProperties": false}
			}
			props := op.input["properties"].(object)
			for _, p := range op.Parameters {
				props[p.Name] = p.Schema
				if p.Required {
					required, _ := op.input["required"].([]any)
					op.input["required"] = append(required, p.Name)
				}
			}
			op.output = op.Responses["200"].Content["application/json"].Schema
			op.adaptMCP(schemas)
			compiler := jsonschema.NewCompiler()
			uri := "urn:snx:" + op.OperationID
			if err := compiler.AddResource(uri, op.input); err != nil {
				panic(err)
			}
			validator, err := compiler.Compile(uri)
			if err != nil {
				panic(err)
			}
			op.validator = validator
			api.operations[op.OperationID] = op
		}
	}
	return api
}

type streams struct {
	upload   io.Reader
	download io.Writer
	emit     func(Event) error
}

func (s *Service) Call(ctx context.Context, op string, input json.RawMessage) (any, error) {
	return s.call(ctx, op, input, streams{})
}

func (s *Service) call(ctx context.Context, name string, input json.RawMessage, stream streams) (any, error) {
	op := s.api().operations[name]
	if op == nil {
		return nil, fault("not_found", "", fmt.Errorf("unknown operation %q", name))
	}
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	data, err := jsonschema.UnmarshalJSON(bytes.NewReader(input))
	if err != nil {
		return nil, fault("invalid_argument", "", err)
	}
	fields, _ := data.(object)
	id, _ := fields["id"].(string)
	if err = op.validator.Validate(data); err != nil {
		return nil, fault("invalid_argument", id, err)
	}
	if _, numeric := fields["ttl"].(json.Number); numeric {
		fields["ttl"] = "0"
		input = mustJSON(fields)
	}
	var args struct {
		CreateInput
		Command
		Cursor int64
		ExecID string `json:"exec_id"`
		PortID string `json:"port_id"`
		Path   string
		Data   *string `json:"data_base64"`
	}
	if err = json.Unmarshal(input, &args); err != nil {
		return nil, fault("invalid_argument", id, err)
	}
	ack := object{"id": id}
	var result any
	switch name {
	case "runner_info":
		info, e := s.Info(ctx)
		if info.GPUs == nil {
			info.GPUs = []string{}
		}
		result, err = info, e
	case "image_list":
		images, e := s.Images(ctx)
		items := make([]Image, 0, len(images))
		for _, image := range images {
			if image.Aliases == nil {
				image.Aliases = []string{}
			}
			if image.Properties == nil {
				image.Properties = map[string]string{}
			}
			items = append(items, image)
		}
		result, err = object{"items": items}, e
	case "sandbox_list":
		boxes, e := s.List(ctx)
		if e != nil {
			return nil, apiFault("", e)
		}
		items := make([]sandboxResult, 0, len(boxes))
		for _, box := range boxes {
			item, e := s.withPorts(ctx, box, nil)
			if e != nil {
				return nil, apiFault(box.ID, e)
			}
			items = append(items, item)
		}
		result = object{"items": items}
	case "sandbox_create", "sandbox_inspect", "sandbox_set_ttl", "sandbox_retry":
		var box Sandbox
		switch name {
		case "sandbox_create":
			box, err = s.Create(ctx, args.CreateInput)
		case "sandbox_inspect":
			box, err = s.Inspect(ctx, id)
		case "sandbox_set_ttl":
			box, err = s.SetTTL(ctx, id, *args.TTL)
		case "sandbox_retry":
			box, err = s.Retry(ctx, id)
		}
		result, err = s.withPorts(ctx, box, err)
	case "sandbox_start":
		result, err = ack, s.Start(ctx, id)
	case "sandbox_stop":
		result, err = ack, s.Stop(ctx, id)
	case "sandbox_remove":
		result, err = ack, s.Remove(ctx, id)
	case "sandbox_exec":
		result, err = s.execute(ctx, id, args.Command, stream.emit)
	case "sandbox_execution":
		result, err = s.Execution(ctx, id, args.ExecID, args.Cursor)
	case "sandbox_ports":
		ports, e := s.Ports(ctx, id)
		result, err = object{"items": ports}, e
	case "sandbox_publish":
		var p PublishInput
		if e := json.Unmarshal(input, &p); e != nil {
			return nil, fault("invalid_argument", id, e)
		}
		result, err = s.Publish(ctx, id, p)
	case "sandbox_unpublish":
		result, err = object{"id": args.PortID}, s.Unpublish(ctx, id, args.PortID)
	case "sandbox_upload":
		if stream.upload != nil {
			result, err = ack, s.Upload(id, args.Path, stream.upload)
		} else {
			result, err = s.inlineUpload(ctx, id, args.Path, args.Data)
		}
	case "sandbox_download":
		if stream.download != nil {
			err = s.Download(id, args.Path, stream.download)
		} else {
			result, err = s.inlineDownload(id, args.Path)
		}
	default:
		panic("missing handler for " + name)
	}
	if err != nil {
		return nil, apiFault(id, err)
	}
	return result, nil
}

type sandboxResult struct {
	Sandbox
	Ports []Port `json:"ports"`
}

func (s *Service) withPorts(ctx context.Context, box Sandbox, err error) (sandboxResult, error) {
	if err != nil {
		return sandboxResult{}, err
	}
	ports, err := s.ports(ctx, box.ID)
	return sandboxResult{box, ports}, err
}

func (s *Service) execute(ctx context.Context, id string, cmd Command, emit func(Event) error) (any, error) {
	exec, err := s.Exec(ctx, id, cmd)
	if err != nil || !valueOr(cmd.Sync, true) {
		return exec, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, err := s.Watch(ctx, id, exec.ID)
	if err != nil {
		return nil, err
	}
	for event := range events {
		if emit != nil {
			if err := emit(event); err != nil {
				return nil, err
			}
		}
		if event.Type == "exit" {
			if emit != nil {
				return nil, nil
			}
			// Reload the bounded journal instead of retaining a potentially unbounded stream.
			return s.Execution(ctx, id, exec.ID, 0)
		}
	}
	return nil, errors.New("execution stream ended without exit event")
}

func apiFault(id string, err error) *Fault {
	var f *Fault
	switch {
	case errors.As(err, &f):
	case errors.Is(err, ErrNotFound):
		return fault("not_found", id, err)
	case errors.Is(err, ErrBusy):
		return fault("busy", id, err)
	default:
		return fault("internal", id, err)
	}
	out := *f
	if out.Code == "invalid_request" {
		out.Code = "invalid_argument"
	}
	if out.ID == "" {
		out.ID = id
	}
	return &out
}
