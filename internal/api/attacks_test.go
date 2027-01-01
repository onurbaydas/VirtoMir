package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/flows"
	"github.com/onurbaydas/virtomir/internal/ids"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func TestMachinesByAddress(t *testing.T) {
	m := machinesByAddress([]flows.Machine{
		{ID: "a", Name: "web", NICs: []flows.NIC{{Addresses: []netip.Addr{netip.MustParseAddr("::ffff:10.0.0.5"), netip.MustParseAddr("fd00::5")}}}},
		{ID: "b", Name: "db", Host: "hv-02", NICs: []flows.NIC{{Addresses: []netip.Addr{netip.MustParseAddr("10.0.0.6")}}}},
	})
	if m["10.0.0.5"].Name != "web" || m["fd00::5"].ID != "a" || m["10.0.0.6"].Host != "hv-02" || len(m) != 3 {
		t.Errorf("%+v", m)
	}
}

// attackEngine finds what it is told.
type attackEngine struct{ found []ids.Finding }

func (attackEngine) Rules(context.Context) (int, error) { return 5000, nil }
func (e attackEngine) Listen(ctx context.Context, _ []string, up func(), found func(ids.Finding)) error {
	for _, f := range e.found {
		found(f)
	}
	up()
	<-ctx.Done()
	return nil
}

func TestAttacks(t *testing.T) {
	b := &trafficBackend{fws: map[string]virt.Firewall{}, acls: map[string][]virt.FirewallRule{}}
	b.domains = []virt.Domain{{UUID: "w", Name: "web", State: virt.StateRunning}, {UUID: "d", Name: "db", State: virt.StateRunning}}
	b.netList = []virt.VNetwork{{Name: "default", Bridge: "virbr0", Mode: "nat", Active: true, Subnet: "192.168.122.1/24"}}
	s := newTestServer(b, &fakeLive{})
	s.traffic = newFlowsAPI(s, "")
	ms, err := s.traffic.local(t.Context())
	if err != nil || len(ms) != 2 || len(ms[0].NICs[0].Addresses) == 0 {
		t.Fatalf("%+v %v", ms, err)
	}
	web, now := ms[0].NICs[0].Addresses[0].String(), time.Now()
	a := newAttacksAPI(s, "")
	s.attacks = a
	a.svc, _ = ids.Open("", attackEngine{[]ids.Finding{
		{Rule: 1, What: "ET MALWARE calls home", Severity: 1, From: web, To: "203.0.113.9", Last: now},
		{Rule: 2, What: "ET SCAN from outside", Severity: 2, From: "198.51.100.7", To: web, Last: now},
		{Rule: 3, What: "only odd", Severity: 3, From: ms[1].NICs[0].Addresses[0].String(), To: "203.0.113.9", Last: now},
	}}, slog.New(slog.DiscardHandler))
	a.svc.Bridges = func() []string { return []string{"virbr0"} }
	prepared := false
	a.prepare = func(context.Context, func(string)) error { prepared = true; return nil }
	go a.svc.Run(t.Context())
	mux := newRouteMux()
	a.routes(mux)
	call := func(role auth.Role, method, path, body string, want int) (v struct {
		On, Running bool
		ID          string
		Found       []attack
		Findings    []any
		Quiet       []ids.Quiet
	}) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/traffic/attacks"+path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "x", Role: role}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		return v
	}
	call(auth.Viewer, "GET", "", "", http.StatusForbidden)
	for _, c := range [][2]string{{"POST", "/on"}, {"POST", "/off"}, {"PUT", "/quiet"}, {"DELETE", ""}} {
		call(auth.Operator, c[0], c[1], "{}", http.StatusForbidden)
	}
	if v := call(auth.Operator, "GET", "", "", http.StatusOK); v.On || len(s.Attacks(t.Context())) != 0 {
		t.Errorf("%+v", v)
	}
	call(auth.Admin, "POST", "/on", "{}", http.StatusAccepted)
	until := time.Now().Add(10 * time.Second)
	for v := call(auth.Operator, "GET", "", "", http.StatusOK); !v.Running; v = call(auth.Operator, "GET", "", "", http.StatusOK) {
		if time.Now().After(until) {
			t.Fatalf("it does not run: %+v", v)
		}
		time.Sleep(5 * time.Millisecond)
	}
	v := call(auth.Operator, "GET", "", "", http.StatusOK)
	if !prepared || len(v.Found) != 3 || len(v.Findings) != 0 {
		t.Fatalf("%+v", v)
	}
	for _, f := range v.Found {
		if f.Rule == 1 && (f.FromMachine == nil || f.FromMachine.Name != "web" || f.ToMachine != nil) || f.Rule == 2 && (f.FromMachine != nil || f.ToMachine == nil) {
			t.Errorf("%+v", f)
		}
	}
	// Only what comes from a machine, and is more than odd, is worth an alert.
	if x := s.Attacks(t.Context()); len(x) != 1 || x["w"].Machine != "web" || x["w"].What != "ET MALWARE calls home (to 203.0.113.9)" {
		t.Errorf("%+v", x)
	}
	if v := call(auth.Admin, "PUT", "/quiet", `{"rule":1,"address":"`+web+`"}`, http.StatusOK); len(v.Found) != 2 || len(v.Quiet) != 1 || len(s.Attacks(t.Context())) != 0 {
		t.Errorf("%+v", v)
	}
	call(auth.Admin, "PUT", "/quiet", `{"rule":0}`, http.StatusUnprocessableEntity)
	if v := call(auth.Admin, "PUT", "/quiet", `{"rule":1,"address":"`+web+`","heard":true}`, http.StatusOK); len(v.Quiet) != 0 {
		t.Errorf("%+v", v)
	}
	if v := call(auth.Admin, "DELETE", "", "", http.StatusOK); len(v.Found) != 0 {
		t.Errorf("%+v", v)
	}
	if v := call(auth.Admin, "POST", "/off", "", http.StatusOK); v.On {
		t.Errorf("%+v", v)
	}
}
