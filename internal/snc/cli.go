package snc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	spec "snx"
)

// Run sends an OpenAPI operation to a runner over HTTP.
func Run(ctx context.Context, args []string, endpoint string, stdin io.Reader, stdout io.Writer) error {
	operations := spec.Operations(spec.Parse())
	flags := flag.NewFlagSet("snc", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&endpoint, "url", endpoint, "runner base URL (or set SNX_URL)")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) || len(args) == 0 {
		fmt.Fprintln(stdout, "Usage: snc [--url URL] COMMAND [FLAGS]")
		for _, name := range slices.Sorted(maps.Keys(operations)) {
			fmt.Fprintln(stdout, " ", name)
		}
		fmt.Fprintln(stdout, "Set SNX_URL or pass --url. Run snc COMMAND --help for its flags.")
		return nil
	}
	if err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return errors.New("command required (see snc --help)")
	}
	name := flags.Arg(0)
	op := operations[name]
	if op == nil {
		return fmt.Errorf("unknown command %q (see snc --help)", name)
	}
	return runOperation(ctx, op, flags.Args()[1:], endpoint, stdin, stdout)
}

func runOperation(ctx context.Context, op *spec.Operation, args []string, endpoint string, stdin io.Reader, stdout io.Writer) error {
	flags := flag.NewFlagSet(op.OperationID, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	jsonBody := op.RequestBody.Content["application/json"].Schema
	_, binary := op.RequestBody.Content["application/octet-stream"]
	fields := map[string]json.RawMessage{}
	add := func(name string, schema spec.Object, required bool) {
		kind, _ := schema["type"].(string)
		// The duration fields accept either a string or the JSON integer zero.
		if _, ok := schema["oneOf"]; ok && name == "ttl" {
			kind = "duration"
		}
		help := kind
		if required {
			help += " (required)"
		}
		if description, ok := schema["description"].(string); ok {
			help += " " + description
		}
		flags.Func(name, help, func(value string) error {
			if _, exists := fields[name]; exists {
				return errors.New("flag already set")
			}
			raw, err := cliValue(kind, value)
			if err == nil {
				fields[name] = raw
			}
			return err
		})
	}
	for _, p := range op.Parameters {
		add(p.Name, p.Schema, p.Required)
	}
	if jsonBody != nil {
		required, _ := jsonBody["required"].([]any)
		for key, schema := range jsonBody["properties"].(spec.Object) {
			add(key, schema.(spec.Object), slices.Contains(required, any(key)))
		}
	}
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(stdout, "Usage: snc [--url URL] %s [FLAGS]\n%s\n", op.OperationID, op.Summary)
		if binary {
			fmt.Fprintln(stdout, "Reads file bytes from standard input.")
		}
		flags.VisitAll(func(f *flag.Flag) {
			fmt.Fprintf(stdout, "  --%s %s\n", f.Name, f.Usage)
		})
		return nil
	}
	if err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q (see snc %s --help)", flags.Arg(0), op.OperationID)
	}

	base, err := url.Parse(endpoint)
	if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return errors.New("set SNX_URL or --url to an HTTP(S) runner base URL without a query or fragment")
	}
	path := op.Path
	query := url.Values{}
	for _, p := range op.Parameters {
		raw := fields[p.Name]
		delete(fields, p.Name)
		value := string(raw)
		if len(raw) != 0 && raw[0] == '"' {
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
		}
		switch p.In {
		case "path":
			if value == "" {
				return fmt.Errorf("--%s is required", p.Name)
			}
			escaped := url.PathEscape(value)
			if value == "." || value == ".." {
				escaped = strings.ReplaceAll(value, ".", "%2E")
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", escaped)
		case "query":
			if raw != nil {
				query.Set(p.Name, value)
			}
		default:
			return fmt.Errorf("unsupported parameter location %q", p.In)
		}
	}
	base.RawPath = strings.TrimRight(base.EscapedPath(), "/") + path
	base.Path, err = url.PathUnescape(base.RawPath)
	if err != nil {
		return err
	}
	base.RawQuery = query.Encode()
	var body io.Reader
	var contentType string
	switch {
	case binary:
		body, contentType = stdin, "application/octet-stream"
	case jsonBody != nil && (op.RequestBody.Required || len(fields) != 0):
		data, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		body, contentType = bytes.NewReader(data), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, op.Method, base.String(), body)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if message := strings.TrimSpace(string(data)); message != "" {
			return errors.New(message)
		}
		return fmt.Errorf("runner returned HTTP %s", resp.Status)
	}
	_, err = io.Copy(stdout, resp.Body)
	return err
}

func cliValue(kind, value string) (json.RawMessage, error) {
	switch kind {
	case "string":
		return json.Marshal(value)
	case "duration":
		if value == "0" {
			return json.RawMessage("0"), nil
		}
		return json.Marshal(value)
	case "integer":
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return strconv.AppendInt(nil, n, 10), nil
		}
	case "boolean":
		if value == "true" || value == "false" {
			return json.RawMessage(value), nil
		}
	case "array", "object":
		value = strings.TrimSpace(value)
		if json.Valid([]byte(value)) && ((kind == "array" && value[0] == '[') || (kind == "object" && value[0] == '{')) {
			return json.RawMessage(value), nil
		}
	default:
		return nil, fmt.Errorf("unsupported flag type %q", kind)
	}
	return nil, fmt.Errorf("expected %s", kind)
}
