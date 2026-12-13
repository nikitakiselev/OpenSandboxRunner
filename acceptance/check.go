// Command acceptance exercises SNX over the public API from its Linux host.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"time"

	"github.com/lxc/incus/shared/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type obj = map[string]any

var (
	endpoint = strings.TrimSuffix(os.Getenv("SNX_URL"), "/")
	base     = os.Getenv("BASE")
	a, b     = os.Getenv("SNX_A"), os.Getenv("SNX_B")
	client   = &http.Client{Timeout: 180 * time.Second}
	session  *mcp.ClientSession
)

func check(ok bool, format string, args ...any) {
	if !ok {
		panic(fmt.Sprintf(format, args...))
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func box(id string) string { return "/sandboxes/" + id }

func request(method, path string, input any) *http.Response {
	data, raw := input.([]byte)
	if !raw && input != nil {
		var err error
		data, err = json.Marshal(input)
		must(err)
	}
	req, err := http.NewRequest(method, endpoint+"/api/v1"+path, bytes.NewReader(data))
	must(err)
	if !raw {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	must(err)
	return res
}

func read(res *http.Response) []byte {
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	must(err)
	return data
}

func call(method, path string, input any, status int) obj {
	res := request(method, path, input)
	data := read(res)
	check(res.StatusCode == status, "%s %s: %s %s", method, path, res.Status, data)
	var result obj
	must(json.Unmarshal(data, &result))
	return result
}

func get(path string) obj { return call("GET", path, nil, 200) }

func post(path string, input any) obj { return call("POST", path, input, 200) }

func tool(name string, args obj) obj {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "sandbox_" + name, Arguments: args})
	must(err)
	check(!res.IsError, "%s: %v", name, res.StructuredContent)
	// Normalize the SDK's json.Number values with the HTTP decoder.
	raw, err := json.Marshal(res.StructuredContent)
	must(err)
	var result obj
	must(json.Unmarshal(raw, &result))
	return result
}

func stream(id, command string, disconnect bool) (string, string, string, int) {
	res := request("POST", box(id)+"/exec", obj{"command": command})
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	var eid, out, stderr string
	for {
		var ev obj
		must(dec.Decode(&ev))
		switch ev["type"] {
		case "id":
			eid = ev["id"].(string)
			if disconnect {
				return eid, "", "", -1
			}
		case "stdout":
			out += ev["data"].(string)
		case "stderr":
			stderr += ev["data"].(string)
		case "exit":
			check(eid != "" && ev["truncated"] != true, "bad stream: %v", ev)
			return eid, out, stderr, int(ev["exit_code"].(float64))
		default:
			panic(fmt.Sprint(ev))
		}
	}
}

func guest(id, cmd string) string {
	_, out, stderr, code := stream(id, cmd, false)
	check(code == 0, "%s exit %d %s", cmd, code, stderr)
	return strings.TrimSpace(out)
}

func port(id, name string) string {
	for _, item := range get(box(id))["ports"].([]any) {
		p := item.(obj)
		if p["name"] == name && p["state"] == "active" {
			return fmt.Sprintf("%s:%.0f", p["host"], p["host_port"])
		}
	}
	panic("missing " + name)
}

func udp(id string) string {
	c, err := net.DialTimeout("udp", port(id, "metrics"), 3*time.Second)
	must(err)
	defer c.Close()
	must(c.SetDeadline(time.Now().Add(5 * time.Second)))
	const suffix = ":echo"
	_, err = c.Write([]byte(suffix))
	must(err)
	data := make([]byte, 128)
	n, err := c.Read(data)
	must(err)
	marker, ok := strings.CutSuffix(string(data[:n]), suffix)
	check(ok, "UDP echo: %q", data[:n])
	return marker
}

func peerIPv4(data []byte) string {
	var state api.InstanceState
	must(json.Unmarshal(data, &state))
	// SNX attaches its isolated Incus NIC as eth0. Docker can add other NICs.
	for _, addr := range state.Network["eth0"].Addresses {
		if addr.Family == "inet" && addr.Scope == "global" && net.ParseIP(addr.Address).To4() != nil {
			return addr.Address
		}
	}
	panic("B has no global IPv4 address on the Incus NIC eth0")
}

func checkNetwork() {
	udpA, udpB := udp(a), udp(b)
	check(udpA == "alpha" && udpB == "beta", "UDP: %q %q", udpA, udpB)
	const lan = "192.168.88.123:22" // Known Homelab gateway, connect only.
	conn, err := net.DialTimeout("tcp4", lan, 3*time.Second)
	must(err)
	must(conn.Close())
	state, err := exec.Command("incus", "query", "/1.0/instances/"+b+"/state").Output()
	must(err)
	peer := peerIPv4(state)
	check(guest(b, "curl --max-time 3 -fsS http://"+peer+":8000/") == "beta", "B is not serving beta on %s:8000", peer)
	proxy := port(b, "web")
	res, err := client.Get("http://" + proxy)
	must(err)
	check(string(read(res)) == "beta" && res.StatusCode == 200, "wrong proxy service %s", proxy)
	fmt.Println("PASS positive controls", lan, peer+":8000", proxy)
	cmd := fmt.Sprintf(`python3 - <<'PY'
import concurrent.futures, socket
def blocked(addr):
    host,port=addr.split(":")
    try:
        socket.create_connection((host,int(port)), timeout=2).close()
    except TimeoutError:
        return True
    raise RuntimeError("unexpected connection to "+addr)
with concurrent.futures.ThreadPoolExecutor(4) as pool:
    assert all(pool.map(blocked, [%q,%q,%q,%q]))
PY
`, strings.TrimPrefix(endpoint, "http://"), peer+":8000", proxy, lan)
	guest(a, cmd)
	guest(a, "getent ahostsv4 example.com && curl -fsS --max-time 15 https://example.com/ >/dev/null")
	fmt.Println("PASS UDP alpha/beta, blocked API/peer/proxy/LAN, DNS and HTTPS")
}

func checkPage(page obj) {
	var out, stderr string
	for _, c := range page["chunks"].([]any) {
		ev := c.(obj)
		switch ev["type"] {
		case "stdout":
			out += ev["data"].(string)
		case "stderr":
			stderr += ev["data"].(string)
		}
	}
	check(page["execution"].(obj)["exit_code"] == float64(17) && out == "out" && stderr == "err" && page["truncated"] == false, "unexpected execution: %v", page)
}

func checkExec(id string) {
	const cmd = "printf out; printf err >&2; exit 17"
	eid, out, stderr, code := stream(id, cmd, false)
	check(code == 17 && out == "out" && stderr == "err", "sync: %d %q %q", code, out, stderr)
	checkPage(tool("exec", obj{"id": id, "command": cmd}))
	async := post(box(id)+"/exec", obj{"command": cmd, "sync": false})
	path := box(id) + "/executions/"
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		page := get(path + async["id"].(string))
		if page["execution"].(obj)["state"] != "running" {
			checkPage(page)
			break
		}
		check(time.Now().Before(deadline), "async timeout")
	}
	late, _, _, _ := stream(id, "sleep 2; "+cmd, true)
	// Confirm the operation really disappeared before re-reading the SNX journal.
	for deadline := time.Now().Add(40 * time.Second); ; {
		time.Sleep(time.Second)
		ops, err := exec.Command("incus", "operation", "list", "--format=json").Output()
		must(err)
		if !bytes.Contains(ops, []byte(id)) {
			break
		}
		check(time.Now().Before(deadline), "Incus still lists operations for %s", id)
	}
	checkPage(get(path + late))
	page := get(path + eid)
	check(reflect.DeepEqual(page, tool("execution", obj{"id": id, "exec_id": eid})), "execution parity")
	fmt.Println("PASS sync, async, disconnected sync + late exit 17 and out/err, MCP")
}

func checkBase(id string) {
	path := box(id)
	httpBox, mcpBox := get(path), tool("inspect", obj{"id": id})
	check(reflect.DeepEqual(httpBox, mcpBox), "inspect parity: HTTP %#v, MCP %#v", httpBox, mcpBox)
	check(guest(id, "test -z \"$(ls -A /workspace)\" && echo empty") == "empty", "BASE workspace")
	checkExec(id)
	const file = "/tmp/payload"
	payload := []byte{0, 255, 1, 2, 10, 13, 0}
	call("PUT", path+"/files?path="+file, payload, 200)
	args := obj{"id": id, "path": file}
	encoded := tool("download", args)["data_base64"].(string)
	check(encoded == base64.StdEncoding.EncodeToString(payload), "HTTP -> MCP")
	args["data_base64"] = encoded
	args["path"] = "/tmp/copied"
	tool("upload", args)
	res := request("GET", path+"/files?path=/tmp/copied", nil)
	check(bytes.Equal(read(res), payload) && res.StatusCode == 200, "MCP -> HTTP")
	guest(id, `echo late >/tmp/index.html && systemd-run --unit late python3 -m http.server 8000 --directory /tmp &&
 curl --retry 5 --retry-connrefused --retry-delay 1 -fsS http://127.0.0.1:8000/`)
	post(path+"/ports", obj{"name": "late", "protocol": "tcp", "port": 8000})
	res, err := client.Get("http://" + port(id, "late"))
	must(err)
	check(string(read(res)) == "late\n", "late publication")
	fmt.Println("PASS BASE no Git, HTTP/MCP inspect and binary transfers, late publish")
}

// Both requests must reach the server independently. Collect both results,
// including any transport error, before reporting failure and freeing fixtures.
func race(paths []string, input any, conflict string) (string, obj) {
	type result struct {
		path    string
		status  int
		body    obj
		failure any
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for _, p := range paths {
		go func() {
			r := result{path: p}
			defer func() { r.failure = recover(); done <- r }()
			<-start
			res := request("POST", p, input)
			r.status = res.StatusCode
			must(json.Unmarshal(read(res), &r.body))
		}()
	}
	close(start)
	win, lose := <-done, <-done
	if win.status != 200 {
		win, lose = lose, win
	}
	check(win.status == 200 && lose.status == 409 && lose.body["code"] == conflict, "race %s: %+v %+v", conflict, win, lose)
	fmt.Println("PASS race", win.path, "won,", lose.path, conflict)
	return win.path, win.body
}

func checkLimits() {
	list := get("/sandboxes")["items"].([]any)
	check(len(list) == 2, "need exclusive test daemon with just A and B")
	cap := get("/info")["capacity"].(obj)
	free := cap["ram_total"].(float64) - cap["keep_ram"].(float64)
	for _, item := range list {
		var n int
		_, err := fmt.Sscanf(item.(obj)["ram"].(string), "%dGiB", &n)
		must(err)
		free -= float64(n << 30)
	}
	ram := fmt.Sprintf("%dGiB", int64(free)/(2<<30)+1)
	check(free >= 2<<30, "insufficient capacity")
	var paths []string
	for i := range 2 {
		id := post("/sandboxes", obj{"name": fmt.Sprintf("snx-test-%s-%d", a, i), "template": base, "ram": ram, "disk": "4GiB"})["id"].(string)
		defer call("DELETE", box(id), nil, 200)
		fmt.Println("BASE", id, ram)
		if i == 0 {
			checkBase(id)
		}
		post(box(id)+"/stop", nil)
		paths = append(paths, box(id)+"/start")
	}
	race(paths, nil, "insufficient_resources")

	p, winner := race([]string{box(a) + "/ports", box(b) + "/ports"}, publish(31997), "port_busy")
	defer call("DELETE", p+"/"+winner["id"].(string), nil, 200)
	checkRollback()
}

func publish(port int) obj { return obj{"host_port": port, "protocol": "tcp", "port": 8000} }

func checkRollback() {
	// An explicit conflict at the second step must free the first address too.
	// Own the fixture even if create returns 200 unexpectedly or a failed
	// rollback leaves a live instance. Never trust a conflicting ID alone.
	name := "snx-test-" + a + "-rollback"
	defer func() {
		for _, item := range get("/sandboxes")["items"].([]any) {
			sandbox := item.(obj)
			if sandbox["name"] == name {
				call("DELETE", box(sandbox["id"].(string)), nil, 200)
			}
		}
	}()
	failure := call("POST", "/sandboxes", obj{"name": name, "template": base, "ram": "1GiB", "disk": "4GiB",
		"publish": []obj{publish(31996), publish(31997)}}, 409)
	check(failure["code"] == "port_busy" && len(get("/sandboxes")["items"].([]any)) == 4, "rollback: %v", failure)
	path := box(a) + "/ports"
	probe := post(path, publish(31996))
	call("DELETE", path+"/"+probe["id"].(string), nil, 200)
	fmt.Println("PASS second publish failed, sandbox rolled back and first port reusable", failure["id"])
}

func run() {
	check(endpoint != "" && base != "" && a != "" && b != "" && a != b, "set SNX_URL BASE SNX_A SNX_B")
	name := get(box(a))["name"].(string)
	check(strings.HasPrefix(name, "snx-test-") && strings.HasSuffix(name, "-a") && get(box(b))["name"] == strings.TrimSuffix(name, "-a")+"-b", "invalid run IDs")
	m := mcp.NewClient(&mcp.Implementation{Name: "acceptance", Version: "v1"}, nil)
	var err error
	session, err = m.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: endpoint + "/mcp"}, nil)
	must(err)
	defer session.Close()
	checkNetwork()
	checkLimits()
	check(len(get("/sandboxes")["items"].([]any)) == 2, "leaked reservation")
	call("PUT", box(b)+"/files?path=/opt/test/checked", []byte(a), 200)
}

func main() {
	defer func() {
		if err := recover(); err != nil {
			fmt.Fprintln(os.Stderr, "FAIL", err)
			os.Exit(1)
		}
	}()
	run()
}
