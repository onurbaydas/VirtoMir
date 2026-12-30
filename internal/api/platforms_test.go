package api

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/vmware/govmomi/simulator"

	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/project"
)

// vcenter is govmomi's simulated vCenter; its user is user, its password pass-word.
func vcenter(t *testing.T) string {
	t.Helper()
	model := simulator.VPX()
	t.Cleanup(model.Remove)
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	model.Service.TLS = new(tls.Config)
	model.Service.Listen = &url.URL{User: url.UserPassword("user", "pass-word")}
	s := model.Service.NewServer()
	t.Cleanup(s.Close)
	return s.URL.Host
}

// TestAddServer: the certificate is shown before the password goes anywhere, and the password
// never comes back.
func TestAddServer(t *testing.T) {
	srv, host := newTestServer(&fakeBackend{}, &fakeLive{}), vcenter(t)
	body := func(pass, fp string) string {
		b, _ := json.Marshal(map[string]string{"kind": "vmware", "name": "vc", "address": host, "username": "user", "password": pass, "fingerprint": fp})
		return string(b)
	}
	const add = "/api/v1/hypervisors/remotes"
	rec := serveReq(srv, "POST", add, body("pass-word", ""))
	var ask struct{ Confirm Confirm }
	if err := json.Unmarshal(rec.Body.Bytes(), &ask); err != nil || rec.Code != http.StatusOK || ask.Confirm.Fingerprint == "" {
		t.Fatalf("the certificate was not questioned: %d %s", rec.Code, rec.Body)
	}
	if rec = serveReq(srv, "GET", "/api/v1/hypervisors/hosts", ""); !strings.Contains(rec.Body.String(), `"hosts":[]`) {
		t.Errorf("added without a yes: %s", rec.Body)
	}
	if rec = serveReq(srv, "POST", add, body("pass-word", strings.Repeat("ab", 32))); rec.Code < 400 && !strings.Contains(rec.Body.String(), "confirm") {
		t.Errorf("another certificate than the confirmed one: %d %s", rec.Code, rec.Body)
	}
	if rec = serveReq(srv, "POST", add, body("wrong", ask.Confirm.Fingerprint)); rec.Code < 400 || strings.Contains(rec.Body.String(), "refused:") {
		t.Errorf("a wrong password: %d %s", rec.Code, rec.Body)
	}
	if rec = serveReq(srv, "POST", add, body("pass-word", ask.Confirm.Fingerprint)); rec.Code != http.StatusCreated {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"", "/hosts", "/machines", "/vmware@vc/inventory", "/vmware@vc/options", "/vmware@vc/history"} {
		rec = serveReq(srv, "GET", "/api/v1/hypervisors"+path, "")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "pass-word") {
			t.Errorf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec = serveReq(srv, "GET", "/api/v1/hypervisors/vmware@vc/history?range=9999h", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a range of years: %d", rec.Code)
	}
	if rec = serveReq(srv, "PUT", add+"/vmware@vc", `{"username":"user","password":"wrong"}`); rec.Code < 400 {
		t.Errorf("a wrong new password was taken: %d %s", rec.Code, rec.Body)
	}
	if rec = serveReq(srv, "DELETE", add+"/vmware@vc", ""); rec.Code >= 300 {
		t.Errorf("remove: %d %s", rec.Code, rec.Body)
	}
}

// platformServer has the simulated vCenter, one of its machines in project dev and one that
// ann alone may start and stop.
func platformServer(t *testing.T) (permAPI, *Server, []hypervisors.Machine) {
	t.Helper()
	host := vcenter(t)
	hv, err := hypervisors.Open("", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	r := hypervisors.Remote{Kind: hypervisors.VMware, Name: "vc", Address: host, Username: "user", Password: "pass-word"}
	if err := hv.Check(t.Context(), r); err == nil {
		t.Fatal("no certificate question")
	} else if cert := new(imports.UntrustedCert); errors.As(err, &cert) {
		r.Fingerprint = cert.Fingerprint
	}
	if _, err := hv.AddRemote(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	ms, errs := hv.Machines(t.Context())
	if len(errs) > 0 || len(ms) < 3 {
		t.Fatalf("%d machines, %v", len(ms), errs)
	}
	p, perms, srv := permServerWith(t, hv)
	if err := hv.SetTag(hypervisors.Key("vmware@vc", ms[0].ID), func(t *hypervisors.Tag) { t.Project = "dev" }); err != nil {
		t.Fatal(err)
	}
	if err := perms.Create(perm.Grant{Subject: perm.Subject{Kind: "user", Name: "ann"}, Rule: perm.Rule{Relations: []string{perm.View, perm.Operate},
		Object: perm.Object{Kind: perm.Machine, ID: hypervisors.Key("vmware@vc", ms[1].ID)}}}); err != nil {
		t.Fatal(err)
	}
	return p, srv, ms
}

func TestPlatformRights(t *testing.T) {
	p, _, ms := platformServer(t)
	who := map[string]*http.Cookie{}
	for _, u := range []string{"onur", "view", "ann", "dev-op", "dev-view"} {
		who[u] = signIn(t, p.h, u)
	}
	at := func(i int) string { return "hypervisors/vmware@vc/machines/" + ms[i].ID }
	count := func(u string) int {
		rec := do(p.h, "GET", "/api/v1/hypervisors/machines", "", who[u])
		var out struct{ Machines []hypervisors.Machine }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return len(out.Machines)
	}
	for u, n := range map[string]int{"onur": len(ms), "view": len(ms), "ann": 1, "dev-op": 1, "dev-view": 1} {
		if got := count(u); got != n {
			t.Errorf("%s sees %d machines, want %d", u, got, n)
		}
	}
	for _, c := range []struct {
		who, method, path, body string
		ok                      bool
	}{
		{"ann", "GET", at(1), "", true}, {"ann", "GET", at(0), "", false}, {"ann", "GET", at(2), "", false},
		{"ann", "POST", at(1) + "/actions/poweroff", "", true}, {"ann", "POST", at(0) + "/actions/poweroff", "", false},
		{"ann", "DELETE", at(1), "", false}, {"ann", "POST", "hypervisors/remotes", `{}`, false},
		{"dev-op", "GET", at(0), "", true}, {"dev-op", "POST", at(0) + "/actions/poweroff", "", true}, {"dev-op", "POST", at(2) + "/actions/poweroff", "", false},
		{"dev-view", "GET", at(0), "", true}, {"dev-view", "POST", at(0) + "/actions/start", "", false},
		{"dev-view", "PUT", at(0) + "/project", `{"project":""}`, false},
		{"view", "GET", at(2), "", true}, {"view", "POST", at(2) + "/actions/poweroff", "", false},
		{"view", "PUT", "hypervisors/remotes/vmware@vc", `{"password":"x"}`, false}, {"view", "POST", "hypervisors/scan", "", false},
		{"onur", "PUT", at(1) + "/hardware", `{"vcpus":2,"memoryMiB":1024}`, true},
	} {
		rec := do(p.h, c.method, "/api/v1/"+c.path, c.body, who[c.who])
		if ok := rec.Code < 300; ok != c.ok || !ok && rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s %s %s: %d %s, allowed: want %v", c.who, c.method, c.path, rec.Code, rec.Body, c.ok)
		}
	}
}

// TestPlatformProjectLimits: a machine of another platform counts against the project's limits.
func TestPlatformProjectLimits(t *testing.T) {
	p, srv, ms := platformServer(t)
	pj, ok := srv.projects.Get("dev")
	if !ok {
		t.Fatal("no project")
	}
	pj.Limits = project.Limits{Machines: 2, VCPUs: 2}
	if err := srv.projects.Update(pj); err != nil {
		t.Fatal(err)
	}
	onur, op := signIn(t, p.h, "onur"), signIn(t, p.h, "dev-op")
	// ci of this host and one of the vCenter's are in it already.
	if rec := do(p.h, "PUT", "/api/v1/hypervisors/vmware@vc/machines/"+ms[2].ID+"/project", `{"project":"dev"}`, onur); rec.Code != http.StatusConflict {
		t.Errorf("a third machine: %d %s", rec.Code, rec.Body)
	}
	if rec := do(p.h, "PUT", "/api/v1/hypervisors/vmware@vc/machines/"+ms[0].ID+"/hardware", `{"vcpus":8}`, op); rec.Code != http.StatusConflict && rec.Code != http.StatusForbidden {
		t.Errorf("more CPUs than the project has: %d %s", rec.Code, rec.Body)
	}
}

func TestPlatformsForAlerts(t *testing.T) {
	_, srv, ms := platformServer(t)
	var o alerts.Observation
	PlatformsForAlerts(srv.hypervisors, &o)
	if len(o.Machines) != len(ms) || len(o.HostsDown) != 0 || len(o.Hosts) == 0 {
		t.Errorf("%d machines, %d hosts, down %v", len(o.Machines), len(o.Hosts), o.HostsDown)
	}
	if f := srv.platformFacts(); len(f) != 1 || len(f[0].Machines) != len(ms) || f[0].CPUs == 0 {
		t.Errorf("reports %+v", f)
	}
}

func TestKeyOfPath(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/domains/u1/actions/start":                         "u1",
		"/api/v1/hypervisors/proxmox@pve/machines/100/snapshots/a": "proxmox@pve:100",
		"/api/v1/hypervisors/proxmox@pve/options":                  "",
		"/api/v1/hypervisors/machines":                             "",
	} {
		if got, _, _ := keyOfPath(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	for _, r := range [][2]string{{"POST", "hypervisors/detect"}, {"POST", "hypervisors/scan"}, {"POST", "hypervisors/install"}, {"PUT", "hypervisors/remotes/x"},
		{"POST", "hypervisors/x/machines/1/clone"}, {"POST", "hypervisors/x/machines/1/migrate"}, {"POST", "hypervisors/x/machines/1/import"}} {
		if got := requiredRole(r[0], "/api/v1/"+r[1]); got != auth.Admin {
			t.Errorf("%s %s needs %s", r[0], r[1], got)
		}
	}
}
