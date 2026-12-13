package snx

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (op *operation) adaptMCP(schemas object) {
	union := func(a, b any) object { return object{"type": "object", "oneOf": []any{a, b}} }
	switch op.OperationID {
	case "sandbox_exec":
		op.output = union(schemas["Page"], op.output)
	case "sandbox_upload":
		op.input["properties"].(object)["data_base64"] = schemas["InlineData"].(object)["properties"].(object)["data_base64"]
		op.output = union(op.output, schemas["UploadLink"])
		op.Summary += " Omit data_base64 or exceed 64 KiB to get a PUT URL."
	case "sandbox_download":
		op.output = union(schemas["InlineData"], schemas["DownloadLink"])
		op.Summary += " Returns data_base64 up to 64 KiB or a GET URL."
	}
}

func (s *Service) mcpHandler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "snx", Version: "v1"}, nil)
	for name, op := range s.api().operations {
		tool := &mcp.Tool{Name: name, Description: op.Summary, InputSchema: op.input, OutputSchema: op.output}
		server.AddTool(tool, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result, err := s.Call(ctx, name, r.Params.Arguments)
			if err != nil {
				result = apiFault("", err)
			}
			return &mcp.CallToolResult{
				IsError: err != nil, StructuredContent: result, Content: []mcp.Content{&mcp.TextContent{Text: string(mustJSON(result))}},
			}, nil
		})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true})
}

const inlineLimit = 64 << 10

func (s *Service) fileLink(method, id, path string) object {
	return object{"method": method, "url": "http://" + s.cfg.Listen + "/api/v1/sandboxes/" + url.PathEscape(id) + "/files?path=" + url.QueryEscape(path)}
}

func (s *Service) inlineUpload(ctx context.Context, id, path string, data *string) (any, error) {
	if err := checkPath(path, true); err != nil {
		return nil, fault("invalid_argument", id, err)
	}
	if data != nil {
		raw, err := base64.StdEncoding.DecodeString(*data)
		if err != nil {
			return nil, fault("invalid_argument", id, err)
		}
		if len(raw) <= inlineLimit {
			return object{"id": id}, s.Upload(id, path, bytes.NewReader(raw))
		}
	}
	if _, err := s.Inspect(ctx, id); err != nil {
		return nil, err
	}
	return s.fileLink("PUT", id, path), nil
}

type inlineBuffer struct{ data []byte }

func (b *inlineBuffer) Write(p []byte) (int, error) {
	n := min(len(p), inlineLimit-len(b.data))
	b.data = append(b.data, p[:n]...)
	if n != len(p) {
		return n, io.ErrShortBuffer
	}
	return n, nil
}

func (s *Service) inlineDownload(id, path string) (any, error) {
	var buf inlineBuffer
	err := s.Download(id, path, &buf)
	if errors.Is(err, io.ErrShortBuffer) {
		return s.fileLink("GET", id, path), nil
	}
	if err != nil {
		return nil, err
	}
	return object{"data_base64": base64.StdEncoding.EncodeToString(buf.data)}, nil
}
