// Package spec reads the embedded OpenSandboxRunner API contract.
package spec

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed internal/snx/openapi.json
var document string

func Document() string { return document }

type Object = map[string]any

type Operation struct {
	OperationID, Summary string
	Parameters           []struct {
		Name, In string
		Required bool
		Schema   Object
	}
	RequestBody struct {
		Required bool
		Content  map[string]struct{ Schema Object }
	}
	Responses map[string]struct {
		Content map[string]struct{ Schema Object }
	}
	Method, Path string
}

func Parse() Object {
	var doc Object
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		panic(err)
	}
	return doc
}

// Operations resolves the local references in the parsed API document.
func Operations(doc Object) map[string]*Operation {
	var expand func(any) any
	expand = func(v any) any {
		switch node := v.(type) {
		case Object:
			if ref, ok := node["$ref"].(string); ok {
				var target any = doc
				for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					target = target.(Object)[part]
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
	expand(doc["components"])
	basePath := doc["servers"].([]any)[0].(Object)["url"].(string)
	operations := map[string]*Operation{}
	for path, methods := range doc["paths"].(Object) {
		for method, raw := range methods.(Object) {
			data, err := json.Marshal(expand(raw))
			if err != nil {
				panic(err)
			}
			op := &Operation{}
			if err := json.Unmarshal(data, op); err != nil {
				panic(err)
			}
			op.Method, op.Path = strings.ToUpper(method), basePath+path
			operations[op.OperationID] = op
		}
	}
	return operations
}
