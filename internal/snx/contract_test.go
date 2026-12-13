package snx

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestContractParity(t *testing.T) {
	f := fixture(t)
	api, mcp := contracts(t, f.s)
	require.ElementsMatch(t, strings.Fields(`runner_info image_list sandbox_create sandbox_list sandbox_inspect
sandbox_start sandbox_stop sandbox_remove sandbox_set_ttl sandbox_retry sandbox_exec sandbox_execution
sandbox_ports sandbox_publish sandbox_unpublish sandbox_upload sandbox_download`), slices.Collect(maps.Keys(api)))
	require.Equal(t, api, mcp)
	exec := api["sandbox_exec"].Input["properties"].(map[string]any)
	require.Equal(t, true, exec["sync"].(map[string]any)["default"])
	require.Equal(t, "/workspace", exec["workdir"].(map[string]any)["default"])
	cursor := api["sandbox_execution"].Input["properties"].(map[string]any)["cursor"].(map[string]any)
	require.Equal(t, float64(0), cursor["default"])
}

type SchemaPair struct{ Input, Output map[string]any }

func testMCP(t *testing.T, endpoint string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "snx-test", Version: "v1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint + "/mcp"}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	return session
}

// Resolve references independently of the server's schema compiler.
func testResolve(t *testing.T, doc map[string]any, v any) any {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			require.Len(t, x, 1)
			var target any = doc
			for _, k := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				target = target.(map[string]any)[k]
			}
			return testResolve(t, doc, target)
		}
		out := map[string]any{}
		for k, v := range x {
			out[k] = testResolve(t, doc, v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for j, v := range x {
			out[j] = testResolve(t, doc, v)
		}
		return out
	}
	return v
}

func contracts(t *testing.T, s *Service) (map[string]SchemaPair, map[string]SchemaPair) {
	t.Helper()
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	session := testMCP(t, server.URL)
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	actual := map[string]SchemaPair{}
	for _, tool := range tools.Tools {
		require.NotContains(t, actual, tool.Name)
		// Normalize SDK json.Number to the same numeric representation as OpenAPI.
		raw, err := json.Marshal(tool)
		require.NoError(t, err)
		var wire struct{ InputSchema, OutputSchema map[string]any }
		require.NoError(t, json.Unmarshal(raw, &wire))
		actual[tool.Name] = SchemaPair{wire.InputSchema, wire.OutputSchema}
	}
	var doc map[string]any
	require.NoError(t, json.Unmarshal(openAPI, &doc))
	resp, err := server.Client().Get(server.URL + "/openapi.json")
	require.NoError(t, err)
	defer resp.Body.Close()
	var served map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&served))
	require.Equal(t, doc, served)
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	schema := func(name string) any { return testResolve(t, doc, schemas[name]) }
	binary := map[string]any{"type": "string", "format": "binary"}
	base64 := map[string]any{"type": "string", "contentEncoding": "base64"}
	expected := map[string]SchemaPair{}
	routes := map[string]string{}
	for path, methods := range doc["paths"].(map[string]any) {
		for method, op := range methods.(map[string]any) {
			var spec struct {
				OperationID string
				Parameters  []struct {
					Name, In string
					Required bool
					Schema   any
				}
				RequestBody struct {
					Required bool
					Content  map[string]struct{ Schema map[string]any }
				}
				Responses map[string]struct {
					Content map[string]struct{ Schema map[string]any }
				}
			}
			raw, err := json.Marshal(testResolve(t, doc, op))
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &spec))
			name := spec.OperationID
			require.NotContains(t, expected, name)
			routes[name] = strings.ToUpper(method) + " " + path
			body := spec.RequestBody.Content
			input := body["application/json"].Schema
			if input == nil {
				input = map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
			}
			if body != nil {
				require.True(t, spec.RequestBody.Required)
				require.Len(t, body, 1)
			}
			properties := input["properties"].(map[string]any)
			for _, p := range spec.Parameters {
				require.Equal(t, strings.Contains(path, "{"+p.Name+"}"), p.In == "path")
				properties[p.Name] = p.Schema
				if p.Required {
					required, _ := input["required"].([]any)
					input["required"] = append(required, p.Name)
				}
			}
			response := spec.Responses["200"].Content
			require.Equal(t, schema("Fault"), spec.Responses["default"].Content["application/json"].Schema)
			output := response["application/json"].Schema
			switch name {
			case "sandbox_exec":
				require.Len(t, response, 2)
				require.Equal(t, schema("Event"), response["application/x-ndjson"].Schema)
				require.Equal(t, schema("Execution"), output)
				page := actual["sandbox_execution"].Output
				require.Equal(t, schema("Page"), page)
				pageFields := page["properties"].(map[string]any)
				require.Equal(t, schema("Execution"), pageFields["execution"])
				require.Equal(t, schema("Event"), pageFields["chunks"].(map[string]any)["items"])
				require.ElementsMatch(t, []string{"execution", "chunks", "next_cursor", "truncated"}, page["required"])
				require.ElementsMatch(t, []string{"type", "cursor"}, schema("Event").(map[string]any)["required"])
				output = map[string]any{"type": "object", "oneOf": []any{schema("Page"), output}}
			case "sandbox_upload", "sandbox_download":
				require.Len(t, response, 1)
				method := "GET"
				inline := map[string]any{"type": "object", "additionalProperties": false, "required": []any{"data_base64"}, "properties": map[string]any{"data_base64": base64}}
				if name == "sandbox_upload" {
					method = "PUT"
					require.Equal(t, binary, body["application/octet-stream"].Schema)
					properties["data_base64"] = base64
					require.Equal(t, schema("Ack"), output)
					inline = output
				} else {
					require.Equal(t, binary, response["application/octet-stream"].Schema)
				}
				link := map[string]any{"type": "object", "additionalProperties": false, "required": []any{"method", "url"}, "properties": map[string]any{
					"method": map[string]any{"type": "string", "const": method}, "url": map[string]any{"type": "string", "format": "uri"}}}
				output = map[string]any{"type": "object", "oneOf": []any{inline, link}}
			default:
				require.Len(t, response, 1)
				require.NotNil(t, output)
			}
			expected[name] = SchemaPair{input, output}
		}
	}
	const prefix = "/sandboxes/{id}"
	require.Equal(t, map[string]string{
		"runner_info": "GET /info", "image_list": "GET /images", "sandbox_create": "POST /sandboxes", "sandbox_list": "GET /sandboxes",
		"sandbox_inspect": "GET " + prefix, "sandbox_start": "POST " + prefix + "/start", "sandbox_stop": "POST " + prefix + "/stop",
		"sandbox_remove": "DELETE " + prefix, "sandbox_set_ttl": "PATCH " + prefix + "/ttl", "sandbox_retry": "POST " + prefix + "/retry",
		"sandbox_exec": "POST " + prefix + "/exec", "sandbox_execution": "GET " + prefix + "/executions/{exec_id}",
		"sandbox_ports": "GET " + prefix + "/ports", "sandbox_publish": "POST " + prefix + "/ports", "sandbox_unpublish": "DELETE " + prefix + "/ports/{port_id}",
		"sandbox_upload": "PUT " + prefix + "/files", "sandbox_download": "GET " + prefix + "/files",
	}, routes)
	return expected, actual
}
