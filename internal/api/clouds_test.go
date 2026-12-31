package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/jobs"
)

// fakeHetzner has one switched-off machine, and one more when it was asked for.
type fakeHetzner struct {
	mu   sync.Mutex
	sent []string
	made bool
	hold chan struct{} // a firewall takes until it is closed
}

func (f *fakeHetzner) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	const typ = `{"name":"cx23","cores":2,"memory":4,"disk":40,"architecture":"x86","prices":[{"location":"fsn1","price_monthly":{"net":"3.49"}}],"locations":[{"name":"fsn1","available":true}]}`
	machine := func(id, name string) string {
		return `{"id":` + id + `,"name":"` + name + `","status":"off","server_type":` + typ + `,"location":{"name":"fsn1"},"primary_disk_size":40,"public_net":{"ipv4":{"ip":"203.0.113.5"}}}`
	}
	f.mu.Lock()
	if r.Method != http.MethodGet {
		f.sent = append(f.sent, r.Method+" "+r.URL.Path+" "+string(body))
	}
	all := machine("42", "web")
	if f.made {
		all += "," + machine("43", "new")
	}
	hold := f.hold
	f.mu.Unlock()
	status, out := 200, "{}"
	switch p := strings.TrimPrefix(r.URL.Path, "/v1"); r.Method + " " + p {
	case "GET /servers":
		if r.Header.Get("Authorization") != "Bearer right" {
			status, out = 401, `{"error":{"message":"unable to authenticate"}}`
			break
		}
		out = `{"servers":[` + all + `]}`
	case "GET /servers/42", "GET /servers/43":
		out = `{"server":` + machine(p[len("/servers/"):], "web") + `}`
	case "GET /locations":
		out = `{"locations":[{"name":"fsn1","city":"Falkenstein"}]}`
	case "GET /server_types":
		out = `{"server_types":[` + typ + `]}`
	case "GET /images":
		out = `{"images":[{"id":1,"type":"system","description":"Debian 13","architecture":"x86","status":"available"},{"id":2,"type":"system","description":"Debian 13","architecture":"arm","status":"available"}]}`
	case "GET /networks", "GET /ssh_keys":
		out = `{"networks":[],"ssh_keys":[]}`
	case "POST /ssh_keys":
		out = `{"ssh_key":{"id":5}}`
	case "POST /servers":
		f.mu.Lock()
		f.made = true
		f.mu.Unlock()
		out = `{"server":{"id":43}}`
	case "POST /firewalls":
		if hold != nil {
			<-hold
		}
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(out)), Request: r}, nil
}

func (f *fakeHetzner) did(what string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(strings.Join(f.sent, "\n"), what)
}

func TestCloudMachines(t *testing.T) {
	f := &fakeHetzner{}
	clouds.Transport = f
	oldPatience := slowPatience
	t.Cleanup(func() { clouds.Transport, slowPatience = nil, oldPatience })
	accounts, err := imports.OpenAccounts(filepath.Join(t.TempDir(), "clouds.enc"))
	if err != nil {
		t.Fatal(err)
	}
	base := newTestServer(&fakeBackend{}, &fakeLive{})
	srv := NewServer(Options{Backend: &fakeBackend{}, Live: &fakeLive{}, UI: base.ui, Version: "test", Log: base.log, Clouds: accounts, Jobs: jobs.New(t.Context()), Hypervisors: base.hypervisors})
	do := func(method, path, body string, want int) map[string]any {
		t.Helper()
		rec := serveReq(srv, method, path, body)
		if rec.Code != want {
			t.Fatalf("%s %s: %d, not %d: %s", method, path, rec.Code, want, rec.Body)
		}
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	eventually := func(what string, is func() bool) {
		t.Helper()
		for range 300 {
			if is() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(what)
	}

	do("PUT", "/api/v1/clouds", `{"name":"shop","kind":"hetzner","secret":"wrong"}`, http.StatusBadGateway)
	got := do("PUT", "/api/v1/clouds", `{"name":"shop","kind":"hetzner","secret":"right"}`, http.StatusOK)
	if got["hypervisor"] != "hetzner@shop" || got["machines"] != 1.0 || strings.Contains(string(mustJSON(t, got)), "right") {
		t.Fatalf("%v", got)
	}
	do("PUT", "/api/v1/clouds", `{"name":"shop","kind":"vultr","secret":"right"}`, http.StatusUnprocessableEntity)
	do("PUT", "/api/v1/clouds", `{"name":"SHOP","kind":"hetzner","secret":"right"}`, http.StatusUnprocessableEntity)
	const hv = "/api/v1/hypervisors/hetzner@shop"
	if ms := string(mustJSON(t, do("GET", "/api/v1/hypervisors/machines", "", 200))); !strings.Contains(ms, `"monthly":3.49`) {
		t.Error(ms)
	}
	if o := string(mustJSON(t, do("GET", hv+"/options?region=fsn1", "", 200))); !strings.Contains(o, `"cx23"`) || !strings.Contains(o, `"region":"fsn1"`) {
		t.Error(o)
	}
	do("GET", hv+"/options?region=mars", "", http.StatusUnprocessableEntity)

	// Making one: what does not fit is refused before the cloud hears of it.
	spec := func(size, image, key string) string {
		return `{"name":"new","type":"vm","group":"fsn1","size":"` + size + `","image":"` + image + `","network":"public","sshKey":"` + key + `","start":true}`
	}
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ4oQ2p0cGZyb20gYSB0ZXN0IG9ubHkgbm90aGluZyBy test"
	for _, bad := range []string{spec("huge", "1", key), spec("cx23", "2", key), spec("cx23", "1", "")} {
		rec := serveReq(srv, "POST", hv+"/machines", bad)
		if rec.Code == http.StatusAccepted { // the job says it
			var j jobs.Job
			_ = json.Unmarshal(rec.Body.Bytes(), &j)
			eventually("the job never ended", func() bool {
				return strings.Contains(serveReq(srv, "GET", "/api/v1/jobs/"+j.ID, "").Body.String(), "failed")
			})
		} else if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if f.did("POST /v1/servers ") {
		t.Fatal("a machine was made that should not be")
	}
	do("POST", hv+"/machines", spec("cx23", "1", key), http.StatusAccepted)
	eventually("no machine was made", func() bool {
		return strings.Contains(serveReq(srv, "GET", "/api/v1/hypervisors/machines", "").Body.String(), `"43"`)
	})

	do("PUT", hv+"/machines/42/hardware", `{"size":"cx33"}`, http.StatusNoContent)
	do("PUT", hv+"/machines/42/hardware", `{"vcpus":4}`, http.StatusUnprocessableEntity)
	do("PUT", hv+"/machines/42/address", `{"fixed":true}`, http.StatusConflict)
	do("POST", hv+"/machines/42/firewall", `{"protocol":"tcp","ports":"99999"}`, http.StatusUnprocessableEntity)
	do("POST", hv+"/machines/42/firewall", `{"protocol":"tcp","ports":"443"}`, http.StatusNoContent)
	if !f.did(`"port":"22"`) || !f.did(`"port":"443"`) || !f.did(`"server_type":"cx33"`) {
		t.Error(f.sent)
	}
	// A cloud that takes its time does not keep anybody waiting, and goes on when nobody waits.
	f.mu.Lock()
	f.hold = make(chan struct{})
	f.mu.Unlock()
	slowPatience = 10 * time.Millisecond
	job := do("POST", hv+"/machines/42/firewall", `{"protocol":"tcp","ports":"80"}`, http.StatusAccepted)
	close(f.hold)
	eventually("the slow change never ended", func() bool {
		return strings.Contains(serveReq(srv, "GET", "/api/v1/jobs/"+job["id"].(string), "").Body.String(), `"succeeded"`)
	})
	slowPatience = oldPatience

	// An operator switches machines, but a size costs money.
	op := func(method, path, body string) int {
		rec, r := httptest.NewRecorder(), httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("hv", "hetzner@shop")
		r.SetPathValue("id", "42")
		srv.changePlatformMachine(rec, r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "op", Role: auth.Operator})))
		return rec.Code
	}
	if c := op("PUT", hv+"/machines/42/hardware", `{"size":"cx33"}`); c != http.StatusForbidden {
		t.Error("an operator changed the size", c)
	}
	do("DELETE", hv+"/machines/42", "", http.StatusNoContent)
	do("DELETE", "/api/v1/clouds/shop", "", http.StatusNoContent)
	do("GET", hv+"/options", "", http.StatusNotFound)
	if rec := serveReq(srv, "GET", "/api/v1/hypervisors/machines", ""); strings.Contains(rec.Body.String(), "hetzner") {
		t.Error("the machines of a deleted account are still there", rec.Body)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCloudRoles(t *testing.T) {
	const m = "/api/v1/hypervisors/aws@a/machines/eu~i-1"
	for _, c := range [][2]string{{"POST", m + "/firewall"}, {"DELETE", m + "/firewall/r1"}, {"PUT", m + "/address"}, {"PUT", "/api/v1/clouds"}, {"DELETE", "/api/v1/clouds/a"}} {
		if got := requiredRole(c[0], c[1]); got != auth.Admin {
			t.Errorf("%s %s: %v", c[0], c[1], got)
		}
	}
}
