package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/resilience/apps"
	"github.com/onurbaydas/virtomir/internal/resilience/health"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const watchedVM = "11111111-1111-1111-1111-111111111111"

func loopback() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} }

func resilienceFor(t *testing.T, s *Server) (*resilienceAPI, func(method, path, body string) (int, string)) {
	t.Helper()
	a := newResilienceAPI(s, t.TempDir())
	a.hardware = &health.Collector{Root: t.TempDir(), Run: func(context.Context, string, ...string) ([]byte, error) { return nil, context.Canceled }}
	mux := newRouteMux()
	a.routes(mux)
	return a, func(method, path, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "onur", Role: auth.Admin}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
}

func TestResilienceHealthAlone(t *testing.T) {
	_, req := resilienceFor(t, newTestServer(&fakeBackend{}, &fakeLive{}))
	if code, body := req("POST", "/api/v1/resilience/health/look", ""); code != 200 || !strings.Contains(body, `"findings":[]`) {
		t.Fatalf("look: %d %s", code, body)
	}
	if code, _ := req("PUT", "/api/v1/resilience/health/settings", `{"autoEvacuate":true}`); code != http.StatusConflict {
		t.Errorf("emptying by itself without a cluster: %d", code)
	}
	if code, _ := req("POST", "/api/v1/resilience/evacuation", ""); code != http.StatusConflict {
		t.Errorf("evacuation without a cluster: %d", code)
	}
	if code, _ := req("GET", "/api/v1/resilience/health/history?key=nothing", ""); code != http.StatusNotFound {
		t.Errorf("history of nothing: %d", code)
	}
}

func TestResilienceEvacuationNeedsRoom(t *testing.T) {
	vm := virt.Domain{UUID: watchedVM, Name: "web", State: virt.StateRunning, MaxMemoryKiB: 4 << 20}
	a, b := newTestNode(t, "alpha", []virt.Domain{vm}), newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	api, req := resilienceFor(t, a.api)

	b.lv.backlog = [][]byte{[]byte(`{"host":{"memTotalKiB":4194304,"memUsedKiB":4000000}}`)}
	code, body := req("GET", "/api/v1/resilience/evacuation", "")
	var p evacuationPlan
	if err := json.Unmarshal([]byte(body), &p); err != nil || code != 200 || len(p.Problems) != 1 || len(p.Moves) != 0 {
		t.Fatalf("a full neighbour: %d %s", code, body)
	}
	if code, _ := req("POST", "/api/v1/resilience/evacuation", ""); code != http.StatusConflict {
		t.Errorf("started without room: %d", code)
	}

	b.lv.backlog = [][]byte{[]byte(`{"host":{"memTotalKiB":33554432,"memUsedKiB":1048576}}`)}
	if _, body = req("GET", "/api/v1/resilience/evacuation", ""); !strings.Contains(body, `"problems":[]`) || !strings.Contains(body, `"web"`) {
		t.Fatalf("with room: %s", body)
	}

	// A failing host is emptied by itself only when asked for, and only after two looks.
	bad := []health.Finding{{Name: "disk sda", Urgency: health.Now, HostAtRisk: true, Text: "x"}}
	now := time.Now()
	started := func() bool { api.mu.Lock(); defer api.mu.Unlock(); return api.job != "" }
	api.autoEvacuate(t.Context(), bad, now)
	api.autoEvacuate(t.Context(), bad, now)
	if started() {
		t.Fatal("emptied without being asked to")
	}
	if code, body := req("PUT", "/api/v1/resilience/health/settings", `{"autoEvacuate":true}`); code != 200 {
		t.Fatalf("settings: %d %s", code, body)
	}
	api.autoEvacuate(t.Context(), nil, now)
	api.autoEvacuate(t.Context(), bad, now)
	if started() {
		t.Fatal("emptied after a single look")
	}
	api.autoEvacuate(t.Context(), bad, now)
	if !started() {
		t.Fatalf("not emptied: %s", api.refused)
	}
	first := api.job
	for range 200 { // the fake backend cannot move anything: the job ends, one way or the other
		if j, _ := a.api.jobs.Get(first); j.State != jobs.Running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	api.autoEvacuate(t.Context(), bad, now.Add(time.Hour))
	if api.job != first {
		t.Error("emptied again within a day")
	}
}

func TestResilienceAppChecks(t *testing.T) {
	b := &fakeBackend{domains: []virt.Domain{{UUID: watchedVM, Name: "db", State: virt.StateRunning}}}
	s := newTestServer(b, &fakeLive{})
	a, req := resilienceFor(t, s)
	path := "/api/v1/domains/" + watchedVM + "/app-checks"
	if code, body := req("PUT", path, `{"enabled":true,"checks":[{"kind":"service","name":"x; reboot"}]}`); code != 422 {
		t.Fatalf("a bad name: %d %s", code, body)
	}
	if code, body := req("PUT", path, `{"enabled":true,"service":"postgresql","restartMachine":true,"checks":[{"kind":"heartbeat","name":"db"}],"done":[{"at":"2026-01-01T00:00:00Z","step":"machine"}]}`); code != 200 || strings.Contains(body, `"done"`) {
		t.Fatalf("saving: %d %s", code, body)
	}
	w := a.apps.book.Get().Watches[watchedVM]

	// The fake guest gives no age: unknown, so nothing is done.
	a.apps.states[watchedVM] = &apps.State{}
	here := map[string]virt.Domain{watchedVM: b.domains[0]}
	a.apps.check(t.Context(), w, b.domains[0], here, nil)
	if st := a.apps.states[watchedVM]; st.Health != "unknown" {
		t.Fatalf("no answer: %+v", st)
	}
	// A port nobody can reach: the service is restarted first, then the machine.
	w.Checks = []apps.Check{{Kind: apps.TCP, Port: 1}}
	lo := loopback()
	for range w.Failures {
		a.apps.check(t.Context(), w, b.domains[0], here, lo)
	}
	if !strings.Contains(strings.Join(b.calls, "\n"), "postgresql") || b.lastAction != "" {
		t.Fatalf("first step: calls %v, action %q", b.calls, b.lastAction)
	}
	a.apps.states[watchedVM].Until = time.Time{}
	for range w.Failures {
		a.apps.check(t.Context(), w, b.domains[0], here, lo)
	}
	if b.lastAction != virt.ActionReboot {
		t.Fatalf("second step: %q", b.lastAction)
	}
	if n := len(a.apps.book.Get().Watches[watchedVM].Done); n != 2 {
		t.Errorf("%d steps remembered, want 2", n)
	}
	// While a backup runs nothing counts.
	hold := make(chan struct{})
	s.jobs.Start("backup", "Back up db", func(context.Context, func(string)) (string, error) { <-hold; return "", nil })
	a.apps.check(t.Context(), w, b.domains[0], here, lo)
	if st := a.apps.states[watchedVM]; st.Health != "quiet" {
		t.Errorf("during a backup: %+v", st)
	}
	close(hold)
	if code, _ := req("DELETE", path, ""); code != http.StatusNoContent {
		t.Errorf("delete: %d", code)
	}
}

func TestResilienceKeepsItsFiles(t *testing.T) {
	dir := t.TempDir()
	s := newTestServer(&fakeBackend{}, &fakeLive{})
	a := newResilienceAPI(s, dir)
	if _, err := a.settings.Change(func(h *healthSettings) error { h.AutoEvacuate = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !newResilienceAPI(s, dir).settings.Get().AutoEvacuate {
		t.Errorf("settings lost: %s", filepath.Join(dir, "health-settings.json"))
	}
}
