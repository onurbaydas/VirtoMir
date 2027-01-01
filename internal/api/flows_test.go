package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/flows"
	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// trafficBackend is a host with two machines whose firewalls are kept in memory.
type trafficBackend struct {
	fakeBackend
	fws  map[string]virt.Firewall
	acls map[string][]virt.FirewallRule
}

func (b *trafficBackend) MachineAddresses(context.Context) ([]virt.MachineAddresses, error) {
	nic := func(a string) []virt.NICAddress {
		return []virt.NICAddress{{Network: "default", Bridge: "virbr0", Addresses: []netip.Addr{netip.MustParseAddr(a)}}}
	}
	return []virt.MachineAddresses{{UUID: "w", Name: "web", NICs: nic("192.168.122.10")}, {UUID: "d", Name: "db", NICs: nic("192.168.122.20")}}, nil
}
func (b *trafficBackend) Firewall(id string) (virt.Firewall, error) {
	fw := b.fws[id]
	fw.Adapters = []string{"52:54:00:00:00:01"}
	return fw, nil
}
func (b *trafficBackend) SetFirewall(id string, fw virt.Firewall) (virt.FirewallResult, error) {
	for _, a := range fw.ACLs {
		if b.acls[a] == nil {
			return virt.FirewallResult{}, errors.New("no filter " + a)
		}
	}
	b.fws[id] = fw
	return virt.FirewallResult{}, nil
}
func (b *trafficBackend) RemoveFirewall(string) error { return nil }
func (b *trafficBackend) DefineACL(id string, r []virt.FirewallRule) error {
	b.acls[id] = r
	return nil
}
func (b *trafficBackend) RemoveACL(id string) error { delete(b.acls, id); return nil }
func (b *trafficBackend) ACLUsers() (map[string][]string, error) {
	out := map[string][]string{}
	for id, fw := range b.fws {
		for _, a := range fw.ACLs {
			if fw.Enabled {
				out[a] = append(out[a], id)
			}
		}
	}
	return out, nil
}
func (b *trafficBackend) DefineFirewall(string, virt.Firewall) error { return nil }

func TestTrafficAPI(t *testing.T) {
	b := &trafficBackend{fws: map[string]virt.Firewall{}, acls: map[string][]virt.FirewallRule{}}
	b.domains = []virt.Domain{{UUID: "w", Name: "web", State: virt.StateRunning}, {UUID: "d", Name: "db", State: virt.StateRunning}, {UUID: "t", Name: "base", Template: true}}
	b.netList = []virt.VNetwork{{Name: "default", Bridge: "virbr0", Mode: "nat", Active: true, Subnet: "192.168.122.1/24"}}
	s := newTestServer(b, &fakeLive{})
	s.netacls, _ = netacl.Open("")
	a := newFlowsAPI(s, t.TempDir())
	a.server = func(string) (admin.Host, error) { return nil, errors.New("not in a test") }
	a.m.Table.Netlink = func(context.Context) ([]flows.Conn, error) {
		return []flows.Conn{{Protocol: "tcp", From: netip.MustParseAddrPort("192.168.122.10:40000"), To: netip.MustParseAddrPort("192.168.122.20:5432"), Answered: true}}, nil
	}
	if err := a.m.Sample(t.Context()); err != nil {
		t.Fatal(err)
	}
	mux := newRouteMux()
	a.routes(mux)
	call := func(role auth.Role, method, path, body string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/traffic"+path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "x", Role: role}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		var v map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		return v
	}
	for _, p := range []string{"", "/flows", "/machines", "/proposals/d", "/explain?from=w&to=d&protocol=tcp&port=5432"} {
		call(auth.Viewer, "GET", p, "", http.StatusForbidden)
		call(auth.Operator, "GET", p, "", http.StatusOK)
	}
	call(auth.Operator, "PUT", "/tags/db", `{"name":"DB"}`, http.StatusForbidden)
	call(auth.Operator, "POST", "/count-bytes", "", http.StatusForbidden)
	call(auth.Operator, "POST", "/trial/keep", "", http.StatusForbidden)

	if v := call(auth.Operator, "GET", "/flows?days=1", "", 200); len(v["flows"].([]any)) != 1 || v["names"].(map[string]any)["d"] != "db" {
		t.Error(v)
	}
	if v := call(auth.Operator, "GET", "/machines", "", 200); len(v["machines"].([]any)) != 2 {
		t.Error(v)
	}
	call(auth.Admin, "PUT", "/tags/db", `{"name":"DB","machines":["d"]}`, 200)
	call(auth.Admin, "PUT", "/tags/web", `{"name":"Web","prefix":"web"}`, 200)
	call(auth.Admin, "PUT", "/tags/We%20b", `{"name":"Web"}`, http.StatusUnprocessableEntity)
	call(auth.Admin, "PUT", "/segments/db", `{"allow":[],"ping":true}`, 200)
	if v := call(auth.Operator, "GET", "/segments/db/blocked", "", 200); len(v["blocked"].([]any)) != 1 {
		t.Error(v)
	}
	if v := call(auth.Admin, "POST", "/segments/db/enforce", `{}`, http.StatusConflict); len(v["blocked"].([]any)) != 1 || b.fws["d"].Enabled {
		t.Error(v)
	}
	call(auth.Admin, "PUT", "/segments/db", `{"allow":[{"from":"tag:web","protocol":"tcp","ports":"5432"}]}`, 200)
	if v := call(auth.Admin, "POST", "/segments/db/enforce", `{}`, 200); v["trial"] == nil {
		t.Error(v)
	}
	if fw := b.fws["d"]; !fw.Enabled || fw.DefaultIn != "drop" || len(fw.ACLs) != 1 || len(s.netacls.List()) != 1 || len(b.acls[fw.ACLs[0]]) != 2 {
		t.Errorf("%+v %+v", fw, b.acls)
	}
	v := call(auth.Operator, "GET", "/explain?from=w&to=d&protocol=tcp&port=22", "", 200)
	if v["verdict"] != "blocked" || !strings.Contains(v["sentence"].(string), "segment") {
		t.Error(v)
	}
	call(auth.Admin, "POST", "/trial/undo", "", 200)
	if b.fws["d"].Enabled || len(b.acls) != 0 || len(s.netacls.List()) != 0 {
		t.Errorf("left behind: %+v %+v", b.fws, b.acls)
	}
	call(auth.Admin, "POST", "/trial/undo", "", http.StatusNotFound)
	call(auth.Admin, "POST", "/proposals/d/apply", `{"rules":[{"direction":"in","action":"accept","protocol":"tcp","ports":"5432","remote":"192.168.122.10"}]}`, 200)
	if fw := b.fws["d"]; !slices.ContainsFunc(fw.Rules, func(r virt.FirewallRule) bool { return r.Ports == "5432" }) {
		t.Errorf("%+v", fw)
	}
	call(auth.Admin, "POST", "/trial/keep", "", 200)
	call(auth.Operator, "GET", "/explain?from=w&to=d&protocol=tcp&port=x", "", http.StatusUnprocessableEntity)
}
