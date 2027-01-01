package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const envWeb = "11111111-1111-1111-1111-111111111111"

func envsServer(t *testing.T) (*envsAPI, func(role auth.Role, user, method, path, body string, hdr ...string) *httptest.ResponseRecorder) {
	t.Helper()
	b := &fakeBackend{domains: []virt.Domain{{UUID: envWeb, Name: "web", MaxMemoryKiB: 1024}}}
	s := NewServer(Options{Backend: b, Live: &fakeLive{}, Version: "t", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	a, err := newEnvsAPI(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := newRouteMux()
	a.routes(mux)
	return a, func(role auth.Role, user, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: user, Role: role}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
}

func TestEnvsAPI(t *testing.T) {
	_, call := envsServer(t)
	w := call(auth.Admin, "onur", "POST", "/api/v1/envs", `{"name":"Shop","members":[{"machine":"`+envWeb+`","name":"web","group":0}],"limits":{},"operators":false,
		"hook":{"enabled":true,"provider":"github","repo":"me/shop","branches":"","hours":2,"linked":true,"internet":false,"machine":"`+envWeb+`","script":"secret-script"}}`)
	var e struct{ ID string }
	if _ = json.Unmarshal(w.Body.Bytes(), &e); w.Code != http.StatusOK || e.ID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := call(auth.Viewer, "v", "GET", "/api/v1/envs", ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "secret-script") {
		t.Errorf("viewer: %d %s", w.Code, w.Body)
	}
	if w := call(auth.Operator, "op", "POST", "/api/v1/envs/"+e.ID+"/copies", `{"hours":1}`); w.Code != http.StatusConflict {
		t.Errorf("an operator copied an environment only admins may: %d %s", w.Code, w.Body)
	}
	// The test backend cannot copy; it says so instead of pretending.
	if w := call(auth.Admin, "onur", "POST", "/api/v1/envs/"+e.ID+"/copies", `{"hours":1}`); w.Code != http.StatusNotImplemented {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := call(auth.Admin, "onur", "POST", "/api/v1/envs", `{"name":"x","members":[{"machine":"../etc","name":"","group":0}],"limits":{},"operators":false}`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad machine: %d", w.Code)
	}

	hook := "/api/v1/env-hooks/" + e.ID
	body := `{"zen":"x"}`
	if w := call(auth.NoAccess, "", "POST", hook, body, "X-GitHub-Event", "ping"); w.Code != http.StatusUnauthorized {
		t.Errorf("unsigned: %d", w.Code)
	}
	if a, b := call(auth.NoAccess, "", "POST", "/api/v1/env-hooks/ffffffff", body), call(auth.NoAccess, "", "POST", hook, body); a.Body.String() != b.Body.String() || a.Code != b.Code {
		t.Error("an unknown environment can be told from a known one")
	}
	w = call(auth.Admin, "onur", "POST", "/api/v1/envs/"+e.ID+"/secret", "")
	var sec struct{ Secret string }
	_ = json.Unmarshal(w.Body.Bytes(), &sec)
	m := hmac.New(sha256.New, []byte(sec.Secret))
	m.Write([]byte(body))
	if w := call(auth.NoAccess, "", "POST", hook, body, "X-GitHub-Event", "ping", "X-Hub-Signature-256", "sha256="+hex.EncodeToString(m.Sum(nil))); w.Code != http.StatusOK {
		t.Errorf("signed ping: %d %s", w.Code, w.Body)
	}
	if w := call(auth.Admin, "onur", "GET", "/api/v1/envs", ""); strings.Contains(w.Body.String(), sec.Secret) {
		t.Error("the secret is shown again")
	}
	if w := call(auth.Admin, "onur", "DELETE", "/api/v1/envs/"+e.ID, ""); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
}
