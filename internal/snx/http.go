package snx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	api := s.api()
	mux.Handle("/git/", s.Git())
	mux.Handle("/mcp", s.mcpHandler())
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(api.document)
	})
	for _, op := range api.operations {
		mux.HandleFunc(op.Method+" "+op.Path, func(w http.ResponseWriter, r *http.Request) { s.serveOperation(op, w, r) })
	}
	return mux
}

func (op *operation) arguments(r *http.Request) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if op.OperationID != "sandbox_upload" && r.ContentLength != 0 {
		if _, ok := op.RequestBody.Content["application/json"]; !ok {
			return nil, errors.New("unexpected request body")
		}
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&fields); err != nil {
			return nil, err
		}
		if fields == nil || dec.Decode(new(any)) != io.EOF {
			return nil, errors.New("expected a single JSON object")
		}
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	for _, param := range op.Parameters {
		key := param.Name
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("%s must be a %s parameter", key, param.In)
		}
		if param.In == "path" {
			fields[key] = mustJSON(r.PathValue(key))
			continue
		}
		values := query[key]
		delete(query, key)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 {
			return nil, fmt.Errorf("duplicate query parameter %s", key)
		}
		if key == "cursor" {
			n, err := strconv.ParseInt(values[0], 10, 64)
			if err != nil {
				return nil, err
			}
			fields[key] = mustJSON(n)
		} else {
			fields[key] = mustJSON(values[0])
		}
	}
	for k := range query {
		return nil, fmt.Errorf("unexpected query parameter %q", k)
	}
	return json.Marshal(fields)
}

type streamWriter struct {
	http.ResponseWriter
	started bool
}

func (w *streamWriter) Write(data []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(data)
}

func (s *Service) serveOperation(op *operation, w http.ResponseWriter, r *http.Request) {
	input, err := op.arguments(r)
	if err != nil {
		writeFault(w, fault("invalid_argument", r.PathValue("id"), err))
		return
	}
	dst := &streamWriter{ResponseWriter: w}
	var stream streams
	switch op.OperationID {
	case "sandbox_upload":
		stream.upload = r.Body
	case "sandbox_download":
		w.Header().Set("Content-Type", "application/octet-stream")
		stream.download = dst
	case "sandbox_exec":
		enc := json.NewEncoder(dst)
		ctl := http.NewResponseController(w)
		stream.emit = func(event Event) error {
			if !dst.started {
				w.Header().Set("Content-Type", "application/x-ndjson")
			}
			if err := enc.Encode(event); err != nil {
				return err
			}
			return ctl.Flush()
		}
	}
	result, err := s.call(r.Context(), op.OperationID, input, stream)
	if err != nil {
		// A truncated file or NDJSON stream must not end like a successful transfer.
		if dst.started {
			panic(http.ErrAbortHandler)
		}
		writeFault(w, apiFault(r.PathValue("id"), err))
		return
	}
	if result != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	}
}

func writeFault(w http.ResponseWriter, f *Fault) {
	status := http.StatusConflict
	switch f.Code {
	case "invalid_argument":
		status = http.StatusBadRequest
	case "not_found":
		status = http.StatusNotFound
	case "incus_unavailable":
		status = http.StatusServiceUnavailable
	case "internal":
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(f)
}
