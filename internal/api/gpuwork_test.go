package api

import (
	"net/http"
	"testing"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/gpuwork"
	"github.com/onurbaydas/virtomir/internal/perm"
)

// A key for a program asks the models and does nothing else.
func TestModelKey(t *testing.T) {
	s := newTestServer(&fakeBackend{}, &fakeLive{})
	rule, err := perm.Rule{Object: perm.Object{Kind: perm.Models}, Relations: []string{perm.Operate}}.Tidy()
	if err != nil {
		t.Fatal(err)
	}
	key := auth.Identity{Name: "a", Role: auth.Member, Token: "webui", Scope: &auth.Scope{OwnerRole: auth.Operator, Rules: []perm.Rule{rule}}}
	may := func(id auth.Identity, method, path string) bool {
		return s.allowed(id, method, path, requiredRole(method, path))
	}
	for _, c := range []struct {
		method, path string
		key, viewer  bool
	}{
		{"POST", "/api/v1/models/v1/chat/completions", true, false},
		{"POST", "/api/v1/models/v1/embeddings", true, false},
		{"GET", "/api/v1/models/v1/models", true, true},
		{"POST", "/api/v1/models/v1/../settings", false, false},
		{"PUT", "/api/v1/models/settings", false, false},
		{"POST", "/api/v1/models/fetch", false, false},
		{"DELETE", "/api/v1/models/items/x", false, false},
		{"GET", "/api/v1/gpu/jobs", false, true},
		{"POST", "/api/v1/gpu/jobs", false, false},
		{"GET", "/api/v1/gpu/jobs/x/logs", false, false},
		{"GET", "/api/v1/host", false, true},
	} {
		if got := may(key, c.method, c.path); got != c.key {
			t.Errorf("key %s %s: %v", c.method, c.path, got)
		}
		if got := may(auth.Identity{Name: "v", Role: auth.Viewer}, c.method, c.path); got != c.viewer {
			t.Errorf("viewer %s %s: %v", c.method, c.path, got)
		}
	}
	if key.Scope.OwnerRole = auth.Viewer; may(key, "POST", "/api/v1/models/v1/completions") {
		t.Error("a key does no more than its owner may")
	}
	if !may(auth.Identity{Name: "o", Role: auth.Operator}, "DELETE", "/api/v1/gpu/jobs/x") {
		t.Error("operators end their own jobs")
	}
	if !chatter("/api/v1/models/v1/chat/completions") || chatter("/api/v1/models/settings") {
		t.Error("questions stay out of the activity log, changes do not")
	}
}

func TestHostScore(t *testing.T) {
	card := func(job string) gpuwork.Card { return gpuwork.Card{Usable: true, MemTotalMiB: 24000, Job: job} }
	idle, _ := hostScore(gpuJobs{Cards: []gpuwork.Card{card("")}}, 1, 0)
	busy, ok := hostScore(gpuJobs{Cards: []gpuwork.Card{card("x")}, Jobs: []gpuwork.Job{{State: gpuwork.Running}}}, 1, 0)
	long, _ := hostScore(gpuJobs{Cards: []gpuwork.Card{card("x")}, Jobs: []gpuwork.Job{{State: gpuwork.Running}, {State: gpuwork.Waiting}}}, 1, 0)
	if !ok || idle <= busy || busy <= long {
		t.Errorf("%d %d %d", idle, busy, long)
	}
	if _, ok := hostScore(gpuJobs{Cards: []gpuwork.Card{card("")}}, 1, 48000); ok {
		t.Error("too small a card")
	}
}

func TestGPUWorkRoutes(t *testing.T) {
	for path, want := range map[string]int{"/api/v1/models": 200, "/api/v1/gpu/jobs": 200, "/api/v1/gpu/jobs/none/logs": 404, "/api/v1/models/v1/models": 200} {
		if rec := serve(t, &fakeBackend{}, http.MethodGet, path); rec.Code != want {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}
