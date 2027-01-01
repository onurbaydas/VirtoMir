package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/approval"
	"github.com/onurbaydas/virtomir/internal/auth"
)

// A file never does what a second person has to approve.
func TestGitOpsAsksApprovals(t *testing.T) {
	g := newApprovalRig(t)
	g.a.s.approvals, g.a.s.inner = g.a, g.a.mux
	g.a.s.firewallRoutes(g.a.mux)
	if _, err := g.a.store.SetPolicy(approval.Policy{Enabled: true, Kinds: []string{"firewall", "machine"}}, []string{"ada", "bo"}); err != nil {
		t.Fatal(err)
	}
	h := gitopsHost{s: g.a.s}
	for method, path := range map[string]string{http.MethodPut: "/firewall", http.MethodDelete: ""} {
		err := h.Call(t.Context(), "git: x", "", method, "/api/v1/domains/"+heldUUID+path, map[string]any{"enabled": true}, nil)
		if !errors.Is(err, errNeedsApproval) {
			t.Errorf("%s: %v", method, err)
		}
	}
	if ran := g.done(); len(ran) > 0 {
		t.Fatalf("it ran: %q", ran)
	}
	found := g.log.List(10, activity.Filter{})
	if len(found) != 2 || found[0].User != "git: x" || found[0].Status != http.StatusForbidden {
		t.Fatalf("%+v", found)
	}
}

func TestGitOpsAPI(t *testing.T) {
	s := NewServer(Options{Backend: &fakeBackend{}, Live: &fakeLive{}, StateDir: t.TempDir()})
	h := s.Handler()
	call := func(method, path, body string, head map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range head {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := call("POST", "/api/v1/gitops/sources", `{"url":"https://example.com/a/machines.git","token":"tok-1"}`, nil)
	var v struct {
		ID       string
		HasToken bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || !v.HasToken || strings.Contains(w.Body.String(), "tok-1") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w = call("POST", "/api/v1/gitops/sources", `{"url":"file:///etc"}`, nil); w.Code != 422 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body := `{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","repository":{"full_name":"a/machines"}}`
	hook := "/api/v1/gitops-hooks/" + v.ID
	if w = call("POST", hook, body, map[string]string{"X-GitHub-Event": "push"}); w.Code != 401 {
		t.Fatalf("without a secret: %d %s", w.Code, w.Body)
	}
	var sec struct{ Secret string }
	_ = json.Unmarshal(call("POST", "/api/v1/gitops/sources/"+v.ID+"/secret", "", nil).Body.Bytes(), &sec)
	mac := hmac.New(sha256.New, []byte(sec.Secret))
	mac.Write([]byte(body))
	head := map[string]string{"X-GitHub-Event": "push", "X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))}
	if w = call("POST", hook, body, head); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if a, b := call("POST", hook, body, nil), call("POST", "/api/v1/gitops-hooks/nobody", body, nil); a.Code != 401 || a.Body.String() != b.Body.String() {
		t.Fatalf("the answers tell which ones exist: %s %s", a.Body, b.Body)
	}
	if requiredRole("GET", "/api/v1/gitops/sources") != auth.Admin || requiredRole("POST", "/api/v1/gitops/apply") != auth.Admin || requiredRole("POST", hook) != auth.NoAccess || requiredRole("GET", hook) == auth.NoAccess {
		t.Fatal("roles")
	}
}
