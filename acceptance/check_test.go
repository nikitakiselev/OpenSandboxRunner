package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRollbackCleanup(t *testing.T) {
	oldA, oldEndpoint := a, endpoint
	t.Cleanup(func() { a, endpoint = oldA, oldEndpoint })
	a = "sbx-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	name := "snx-test-" + a + "-rollback"

	for _, status := range []int{200, 409} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var deleted atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/sandboxes":
					var body obj
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["name"] != name {
						t.Errorf("missing run-specific name: %v, %v", body, err)
					}
					w.WriteHeader(status)
					fmt.Fprint(w, `{"id":"mine","code":"port_busy"}`)
				case "GET /api/v1/sandboxes":
					fmt.Fprintf(w, `{"items":[{"name":"unrelated","id":"other"},{"name":%q,"id":"mine"}]}`, name)
				case "DELETE /api/v1/sandboxes/mine":
					deleted.Store(true)
					fmt.Fprint(w, `{}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			endpoint = server.URL
			require.Panics(t, checkRollback)
			require.True(t, deleted.Load(), "test sandbox leaked")
		})
	}
}

func TestPeerIPv4(t *testing.T) {
	// The wildcard web listener also responds on the Docker bridge.
	const state = `{"network":{
       "docker0":{"addresses":[{"family":"inet","scope":"global","address":"172.17.0.1"}]},
       "eth0":{"addresses":[
           {"family":"inet6","scope":"link","address":"fe80::1"},
           {"family":"inet","scope":"global","address":"10.232.61.108"}
       ]}
    }}`
	require.Equal(t, "10.232.61.108", peerIPv4([]byte(state)))
	require.Panics(t, func() {
		peerIPv4([]byte(`{"network":{"docker0":{"addresses":[{"family":"inet","scope":"global","address":"172.17.0.1"}]}}}`))
	})
}
