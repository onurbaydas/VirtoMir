package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fake is a VirtoMir with two hosts; "a" answers the call, "b" is reached through it.
type fake struct {
	mu        sync.Mutex
	platforms bool
	*httptest.Server
	calls []string
	body  map[string]any
	jobs  int
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{}
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			reply(w, 401, map[string]string{"error": "sign in"})
			return
		}
		call := r.Method + " " + strings.TrimPrefix(r.URL.RequestURI(), "/api/v1")
		if call == "GET /domains/u1/console/serial" {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_, b, _ := ws.Read(r.Context())
			_ = ws.Write(r.Context(), websocket.MessageBinary, append([]byte("echo:"), b...))
			_ = ws.Close(websocket.StatusNormalClosure, "")
			return
		}
		f.mu.Lock() // the MCP server answers several calls at once
		defer f.mu.Unlock()
		if r.Method != http.MethodGet {
			f.calls = append(f.calls, call)
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body); body != nil {
				f.body = body
			}
		}
		running := map[string]any{"id": "j1", "title": "Create machine", "state": "running", "message": "copying"}
		switch call {
		case "GET /cluster":
			reply(w, 200, map[string]any{"members": []any{
				map[string]any{"id": "a", "name": "hv-01", "self": true, "reachable": true, "version": "1.7.0"},
				map[string]any{"id": "b", "name": "hv-02", "reachable": true, "version": "1.7.0"},
			}})
		case "GET /domains":
			reply(w, 200, map[string]any{"domains": []any{
				map[string]any{"uuid": "u1", "name": "web", "state": "running", "vcpus": 2, "memoryKiB": 2097152},
				map[string]any{"uuid": "u2", "name": "twin", "state": "shutoff", "vcpus": 1, "memoryKiB": 524288},
			}})
		case "GET /attestation/identity":
			reply(w, 200, map[string]any{"noTpm": "this host has no TPM 2.0"})
		case "POST /domains/u1/attestation":
			reply(w, 409, map[string]any{"error": "no report"})
		case "GET /servers":
			reply(w, 200, map[string]any{"servers": []any{
				map[string]any{"id": "host", "name": "hv-01", "kind": "host", "way": "local"},
				map[string]any{"id": "vm-u1", "name": "web", "kind": "machine", "state": "running", "way": "agent"},
				map[string]any{"id": "ssh-1", "name": "mail", "kind": "server", "way": "ssh", "address": "192.0.2.25", "user": "root", "entry": "ssh-1"},
			}})
		case "GET /servers/vm-u1/units?type=service":
			reply(w, 200, map[string]any{"units": []any{map[string]any{"name": "ssh.service", "active": "active"}, map[string]any{"name": "certbot.service", "active": "failed"}}})
		case "POST /servers/vm-u1/run", "POST /servers/ssh-1/run":
			reply(w, 200, map[string]any{"output": "one\ntwo\n", "code": 3})
		case "POST /servers/vm-u1/packages/security":
			f.jobs = 0
			reply(w, 202, running)
		case "POST /servers":
			if f.body["fingerprint"] == nil {
				reply(w, 409, map[string]any{"error": "Confirm it.", "code": "fingerprint", "fingerprint": "SHA256:x"})
				return
			}
			reply(w, 201, map[string]any{"id": "ssh-2"})
		case "GET /hosts/b/domains":
			reply(w, 200, map[string]any{"domains": []any{map[string]any{"uuid": "u3", "name": "twin", "state": "shutoff"}}})
		case "GET /hypervisors/machines":
			if f.platforms {
				reply(w, 200, map[string]any{"machines": []any{map[string]any{"hypervisor": "proxmox@pve", "id": "100", "name": "shop", "state": "running", "vcpus": 2, "memoryMiB": 1024, "node": "pve-01"}}})
				return
			}
			reply(w, 404, map[string]string{"error": "not found"})
		case "GET /hypervisors/proxmox@pve/machines/100":
			reply(w, 200, map[string]any{"snapshots": []any{map[string]any{"name": "before", "created": "2026-12-01T10:00:00Z"}}})
		case "POST /hypervisors/proxmox@pve/machines/100/backup", "POST /hypervisors/proxmox@pve/machines/100/migrate":
			f.jobs = 0
			reply(w, 202, running)
		case "GET /storage/pools", "GET /hosts/b/storage/pools":
			reply(w, 200, map[string]any{"pools": []any{map[string]any{"name": "default", "active": true}}})
		case "GET /storage/pools/default/volumes":
			reply(w, 200, map[string]any{"volumes": []any{map[string]any{"name": "debian.qcow2", "path": "/img/debian.qcow2"}}})
		case "GET /images":
			reply(w, 200, map[string]any{"images": []any{map[string]any{"id": "debian-13", "name": "Debian 13"}}})
		case "POST /domains", "POST /domains/u2/move":
			f.jobs = 0
			reply(w, 202, running)
		case "GET /jobs/j1":
			if f.jobs++; f.jobs > 1 {
				running["state"], running["result"] = "succeeded", "new-uuid"
			}
			reply(w, 200, running)
		case "POST /domains/u1/actions/start":
			reply(w, 409, map[string]string{"error": "web is already running"})
		case "POST /domains/u1/guest/exec":
			reply(w, 200, map[string]any{"exitCode": 7, "stdout": "out\n"})
		case "DELETE /domains/u1?storage=remove":
			reply(w, 200, map[string]any{"keptVolumes": []any{map[string]any{"path": "/img/a.qcow2", "reason": "also used by b"}}})
		default:
			reply(w, 200, map[string]any{})
		}
	}))
	t.Cleanup(f.Close)
	t.Setenv("VIRTOMIR_CONFIG", filepath.Join(t.TempDir(), "c", "config.json"))
	t.Setenv("VIRTOMIR_TOKEN", "")
	t.Setenv("VIRTOMIR_URL", "")
	old := jobPoll
	jobPoll = time.Millisecond
	t.Cleanup(func() { jobPoll = old })
	return f
}

func (f *fake) fingerprint() string { return fingerprintOf(f.Certificate()) }

func runCLI(t *testing.T, in string, args ...string) (string, string, int) {
	t.Helper()
	var out, errs bytes.Buffer
	a := &app{in: strings.NewReader(in), out: &out, err: &errs}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := a.run(ctx, args)
	code := exitCode(err)
	if a.code != 0 {
		code = a.code
	}
	if err != nil {
		errs.WriteString(err.Error())
	}
	return out.String(), errs.String(), code
}

func (f *fake) add(t *testing.T) {
	t.Helper()
	if _, e, code := runCLI(t, "secret\n", "remote", "add", "--fingerprint", f.fingerprint(), "lab", f.URL); code != 0 {
		t.Fatalf("remote add: %d %s", code, e)
	}
}

func TestRemote(t *testing.T) {
	f := newFake(t)
	if _, e, code := runCLI(t, "", "list"); code != 2 || !strings.Contains(e, "remote add") {
		t.Fatalf("no remote: %d %s", code, e)
	}
	// An untrusted certificate is never accepted without somebody saying so.
	_, e, code := runCLI(t, "secret\n", "remote", "add", "lab", f.URL)
	if code != 2 || !strings.Contains(e, f.fingerprint()) {
		t.Fatalf("untrusted: %d %s", code, e)
	}
	// A token VirtoMir refuses is not saved.
	if _, e, code := runCLI(t, "wrong\n", "remote", "add", "--fingerprint", f.fingerprint(), "lab", f.URL); code != 1 || !strings.Contains(e, "API token") {
		t.Fatalf("wrong token: %d %s", code, e)
	}
	f.add(t)
	p, _ := configPath()
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("config: %v %v", st, err)
	}
	if out, _, _ := runCLI(t, "", "remote", "list"); !strings.Contains(out, "lab") || strings.Contains(out, "secret") {
		t.Fatalf("remote list: %s", out)
	}
	// Another certificate at the same address is refused before the token is sent.
	conf, _ := loadConfig()
	r := conf.Remotes["lab"]
	r.Fingerprint = strings.Repeat("0", 64)
	conf.Remotes["lab"] = r
	if err := conf.save(); err != nil {
		t.Fatal(err)
	}
	if _, e, code := runCLI(t, "", "list"); code != 1 || !strings.Contains(e, "certificate changed") {
		t.Fatalf("changed certificate: %d %s", code, e)
	}
}

func TestMachines(t *testing.T) {
	f := newFake(t)
	f.add(t)
	out, e, code := runCLI(t, "", "list")
	if code != 0 || strings.Count(out, "twin") != 2 || !strings.Contains(out, "2 GiB") || !strings.Contains(out, "hv-02") {
		t.Fatalf("list: %d %s %s", code, out, e)
	}
	out, _, _ = runCLI(t, "", "list", "--format", "json")
	var l []Machine
	if json.Unmarshal([]byte(out), &l) != nil || len(l) != 3 || l[2].Host != "hv-02" {
		t.Fatalf("json: %s", out)
	}
	if out, _, _ = runCLI(t, "", "--format=yaml", "list"); !strings.HasPrefix(out, "- host: hv-01\n  uuid: u1\n") {
		t.Fatalf("yaml: %s", out)
	}
	for _, c := range []struct {
		args string
		code int
		call string
		text string
	}{
		{"stop web", 0, "POST /domains/u1/actions/shutdown", ""},
		{"start hv-02/twin", 0, "POST /hosts/b/domains/u3/actions/start", ""},
		{"start twin", 2, "", "hv-01/twin, hv-02/twin"},
		{"start nope", 3, "", "no machine named nope"},
		{"start web", 1, "POST /domains/u1/actions/start", "already running"},
		{"delete web", 2, "", "--yes"},
		{"delete web --yes", 0, "DELETE /domains/u1", ""},
		{"delete --disks --yes web", 0, "DELETE /domains/u1?storage=remove", "Kept /img/a.qcow2: also used by b"},
		{"snapshot create web before", 0, "POST /domains/u1/snapshots", ""},
		{"snapshot restore web before --yes", 0, "POST /domains/u1/snapshots/before/revert", ""},
		{"snapshot restore web before", 2, "", "--yes"},
		{"snapshot nonsense web", 2, "", "Usage"},
		{"exec web -- ls --format", 7, "POST /domains/u1/guest/exec", ""},
		{"migrate hv-01/twin hv-02", 0, "POST /domains/u2/move", "copying"},
		{"migrate web nowhere", 2, "", "no host"},
		{"frobnicate", 2, "", "no command"},
	} {
		f.calls = nil
		_, e, code := runCLI(t, "", strings.Fields(c.args)...)
		if code != c.code || strings.Join(f.calls, ";") != c.call || !strings.Contains(e, c.text) {
			t.Errorf("%s: code %d calls %v err %s", c.args, code, f.calls, e)
		}
		if strings.HasPrefix(c.args, "exec") && len(f.body["argv"].([]any)) != 2 {
			t.Errorf("exec argv: %v", f.body)
		}
	}
}

func TestPlatformMachines(t *testing.T) {
	f := newFake(t)
	f.platforms = true
	f.add(t)
	if out, e, code := runCLI(t, "", "list"); code != 0 || !strings.Contains(out, "PLATFORM") || !strings.Contains(out, "proxmox@pve") || !strings.Contains(out, "1 GiB") {
		t.Fatalf("list: %d %s %s", code, out, e)
	}
	if out, _, code := runCLI(t, "", "snapshot", "list", "shop"); code != 0 || !strings.Contains(out, "before") {
		t.Fatalf("snapshots: %d %s", code, out)
	}
	const at = " /hypervisors/proxmox@pve/machines/100"
	for _, c := range []struct {
		args string
		code int
		call string
	}{
		{"stop shop", 0, "POST" + at + "/actions/shutdown"},
		{"force-off pve-01/shop", 0, "POST" + at + "/actions/poweroff"},
		{"start proxmox@pve:100", 0, "POST" + at + "/actions/start"},
		{"snapshot create shop", 0, "POST" + at + "/snapshots"},
		{"snapshot restore shop before --yes", 0, "POST" + at + "/snapshots/before/revert"},
		{"backup shop", 0, "POST" + at + "/backup"},
		{"migrate shop pve-02", 0, "POST" + at + "/migrate"},
		{"delete shop --yes", 2, ""},
		{"delete shop --disks --yes", 0, "DELETE" + at},
		{"exec shop -- ls", 2, ""},
		{"export shop x", 2, ""},
	} {
		f.calls = nil
		if _, e, code := runCLI(t, "", strings.Fields(c.args)...); code != c.code || strings.Join(f.calls, ";") != c.call {
			t.Errorf("%s: code %d calls %v err %s", c.args, code, f.calls, e)
		}
	}
}

func TestCreate(t *testing.T) {
	f := newFake(t)
	f.add(t)
	key := filepath.Join(t.TempDir(), "k.pub")
	_ = os.WriteFile(key, []byte("ssh-ed25519 AAAA me\n"), 0o600)
	out, e, code := runCLI(t, "", "create", "db", "--image", "debian.qcow2", "--ssh-key", key, "--start")
	if code != 0 || strings.TrimSpace(out) != "new-uuid" {
		t.Fatalf("create: %d %s %s", code, out, e)
	}
	raw, _ := json.Marshal(f.body)
	for _, want := range []string{`"baseImage":"/img/debian.qcow2"`, `"pool":"default"`, `"user":"admin"`, `"sshKeys":["ssh-ed25519 AAAA me"]`, `"network":{"network":"default"}`, `"start":true`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s missing in %s", want, raw)
		}
	}
	if _, e, code = runCLI(t, "", "create", "db", "--image", "debian-13", "--ssh-key", key); code != 0 || f.body["baseImage"] != "catalog:debian-13" {
		t.Errorf("catalogue image: %d %s %v", code, e, f.body)
	}
	if _, e, code := runCLI(t, "", "create", "db", "--iso", "missing.iso"); code != 3 {
		t.Errorf("missing iso: %d %s", code, e)
	}
}

func TestConsole(t *testing.T) {
	f := newFake(t)
	f.add(t)
	out, e, code := runCLI(t, "hello", "console", "web")
	if code != 0 || out != "echo:hello" {
		t.Fatalf("%d %q %s", code, out, e)
	}
}

func TestCompletion(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		if out, _, code := runCLI(t, "", "completion", sh); code != 0 || !strings.Contains(out, "complete-names") {
			t.Errorf("%s: %s", sh, out)
		}
	}
}

func TestServers(t *testing.T) {
	f := newFake(t)
	f.add(t)
	for _, x := range []struct {
		args []string
		code int
		out  string
		call string
	}{
		{[]string{"attest"}, 0, "no TPM", ""},
		{[]string{"attest", "hv-02"}, 0, "unreachable", ""},
		{[]string{"attest", "hv-99"}, 3, "", ""},
		{[]string{"attest", "machine"}, 2, "", ""},
		{[]string{"attest", "machine", "web"}, 1, "", "POST /domains/u1/attestation"},
		{[]string{"server", "list"}, 0, "ssh root@192.0.2.25", ""},
		{[]string{"server", "services", "web", "--failed"}, 0, "certbot.service", ""},
		{[]string{"server", "service", "web", "restart", "nginx"}, 0, "", "POST /servers/vm-u1/units/nginx.service/actions/restart"},
		{[]string{"server", "service", "web", "explode", "nginx"}, 2, "", ""},
		{[]string{"server", "run", "web", "--", "ls", "-l"}, 3, "one\ntwo\n", "POST /servers/vm-u1/run"},
		{[]string{"server", "run", "web", "mail", "--", "ls"}, 3, "mail: two\n", "POST /servers/ssh-1/run"},
		{[]string{"server", "run", "web", "ls"}, 2, "", ""},
		{[]string{"server", "update", "web", "--security"}, 2, "", ""},
		{[]string{"server", "update", "web", "--security", "--yes"}, 0, "", "POST /servers/vm-u1/packages/security"},
		{[]string{"server", "add", "ada@192.0.2.9", "--yes"}, 0, "", "POST /servers"},
		{[]string{"server", "remove", "web", "--yes"}, 2, "", ""},
		{[]string{"server", "remove", "mail", "--yes"}, 0, "", "DELETE /servers/ssh-1"},
		{[]string{"server", "info", "nobody"}, 3, "", ""},
	} {
		f.calls = nil
		out, errs, code := runCLI(t, "pw\n", x.args...)
		if code != x.code || !strings.Contains(out, x.out) {
			t.Errorf("%v: code %d, %q %s", x.args, code, out, errs)
		}
		if x.call == "" && len(f.calls) > 0 || x.call != "" && (len(f.calls) == 0 || f.calls[len(f.calls)-1] != x.call) {
			t.Errorf("%v called %v, want %q", x.args, f.calls, x.call)
		}
	}
}
