package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/auth"
)

func TestWorkflowsAPI(t *testing.T) {
	s := NewServer(Options{Backend: &fakeBackend{}, Live: &fakeLive{}, StateDir: t.TempDir()})
	h := s.Handler()
	call := func(method, path, body, secret string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-VirtoMir-Secret", secret)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := call("POST", "/api/v1/workflows", `{"name":"a","enabled":true,"when":{"kind":"call"},"steps":[{"kind":"tell","text":"x"}]}`, "")
	var v struct{ ID, Secret string }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.ID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w = call("POST", "/api/v1/workflows", `{"name":"a","when":{"kind":"manual"},"steps":[{"kind":"command","script":"id"}]}`, ""); w.Code != 422 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	id := v.ID
	_ = json.Unmarshal(call("POST", "/api/v1/workflows/"+id+"/secret", "", "").Body.Bytes(), &v)
	hook := "/api/v1/workflow-hooks/"
	a, b := call("POST", hook+id, "", "wrong"), call("POST", hook+"nobody", "", v.Secret)
	if a.Code != 401 || a.Body.String() != b.Body.String() {
		t.Fatalf("%d %s %s", a.Code, a.Body, b.Body)
	}
	if w = call("POST", hook+id, "", v.Secret); w.Code != 409 { // right, but nothing runs before RunWorkflows
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for path, want := range map[string]auth.Role{"/api/v1/workflows": auth.Admin, "/api/v1/workflow-runs/x/answer": auth.Admin, hook + id: auth.Viewer} {
		if got := requiredRole("GET", path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	if requiredRole("POST", hook+id) != auth.NoAccess {
		t.Error("the hook needs a sign-in")
	}
}
