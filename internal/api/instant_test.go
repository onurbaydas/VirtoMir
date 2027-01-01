package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/instant"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// instantHost has one backup and nothing else.
type instantHost struct{ instant.Host }

func (instantHost) ListBackups(virt.BackupDir, string) ([]virt.Backup, error) {
	return []virt.Backup{{ID: "web/1", Domain: "web", DomainUUID: "web"}}, nil
}

func TestInstantAPI(t *testing.T) {
	dir := t.TempDir()
	state := `{"proofs":[{"id":"p1","name":"Shop","result":"passed","machines":[{"name":"web<b>","result":"passed","reason":"fine","screen":true,"checks":[]}]}],
	"sessions":[{"id":"s1","state":"moved","machine":{"name":"web-now"}},{"id":"s2","purpose":"proof","state":"running","machine":{"name":"proof-x"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "instant.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "screens"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "screens", "p1-0.png"), []byte("\x89PNG"), 0o600)
	svc, err := instant.Open(instant.Options{Dir: dir, Host: instantHost{}, BackupDir: func() string { return "/b" }})
	if err != nil {
		t.Fatal(err)
	}
	a := &instantAPI{s: newTestServer(&fakeBackend{}, &fakeLive{}), svc: svc}
	mux := newRouteMux()
	a.routes(mux)
	ask := func(role auth.Role, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/instant"+path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), identityKey, auth.Identity{Name: "ayse", Role: role}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	plan := `{"name":"Shop","every":"monthly","day":1,"at":"03:00","enabled":true,"machines":[{"uuid":"web","name":"web","checks":[{"kind":"port","port":80}]}]}`
	for _, c := range []struct {
		role         auth.Role
		method, path string
		body         string
		want         int
	}{
		{auth.Member, "GET", "", "", http.StatusForbidden},
		{auth.Viewer, "GET", "", "", http.StatusOK},
		{auth.Viewer, "GET", "/proofs/p1/report", "", http.StatusForbidden},
		{auth.Operator, "GET", "/proofs/p1/report", "", http.StatusOK},
		{auth.Viewer, "GET", "/proofs/p1/screens/0", "", http.StatusForbidden},
		{auth.Operator, "GET", "/proofs/p1/screens/0", "", http.StatusOK},
		{auth.Operator, "GET", "/proofs/p1/screens/1", "", http.StatusNotFound},
		{auth.Operator, "GET", "/proofs/nope/report", "", http.StatusNotFound},
		{auth.Operator, "POST", "/sessions", `{"backup":"web/1","name":"x"}`, http.StatusForbidden},
		{auth.Admin, "POST", "/sessions", `{"backup":"web/1","name":"../x"}`, http.StatusUnprocessableEntity},
		{auth.Operator, "DELETE", "/sessions/s1", "", http.StatusForbidden},
		{auth.Admin, "DELETE", "/sessions/none", "", http.StatusNotFound},
		{auth.Admin, "DELETE", "/sessions/s1", "", http.StatusNoContent},
		{auth.Operator, "PUT", "/plans", plan, http.StatusForbidden},
		{auth.Admin, "PUT", "/plans", plan, http.StatusOK},
		{auth.Admin, "PUT", "/plans", strings.Replace(plan, `"port":80`, `"port":0`, 1), http.StatusUnprocessableEntity},
		{auth.Admin, "DELETE", "/plans/none", "", http.StatusNotFound},
		{auth.Admin, "PUT", "/settings", `{"senseOff":true,"moveLimitMiB":100}`, http.StatusOK},
		{auth.Admin, "POST", "/senses/web/fine", `{"backup":"web/1"}`, http.StatusNotFound},
		{auth.Operator, "POST", "/looks", `{"backup":"web/1"}`, http.StatusForbidden},
		{auth.Operator, "GET", "/looks/s2/databases/mysql/shop/dump", "", http.StatusForbidden},
		{auth.Admin, "GET", "/looks/s2/databases/mysql/shop/dump", "", http.StatusNotFound},
		{auth.Operator, "GET", "/looks/s2/folder?path=/", "", http.StatusForbidden},
		{auth.Operator, "GET", "/looks/s2/message?path=/var/mail/ali", "", http.StatusForbidden},
		{auth.Admin, "GET", "/looks/s2/file?path=/etc/hosts", "", http.StatusNotFound},
		{auth.Admin, "GET", "/looks/none/messages?path=/var/mail/ali", "", http.StatusNotFound},
		{auth.Admin, "GET", "/looks/none/databases/mysql/shop/tables", "", http.StatusNotFound},
		{auth.Operator, "POST", "/prove", `{"backup":"web/1"}`, http.StatusForbidden},
	} {
		if w := ask(c.role, c.method, c.path, c.body); w.Code != c.want {
			t.Errorf("%s %s %s: %d, want %d: %s", c.role, c.method, c.path, w.Code, c.want, w.Body)
		}
	}
	body := ask(auth.Viewer, "GET", "", "").Body.String()
	if strings.Contains(body, "proof-x") || !strings.Contains(body, `"nextRun"`) {
		t.Errorf("overview: %s", body)
	}
	if page := ask(auth.Operator, "GET", "/proofs/p1/report", ""); strings.Contains(page.Body.String(), "web<b>") || !strings.Contains(page.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Error("a machine's name is markup in the report")
	}
}

func TestWaitDatabases(t *testing.T) {
	n := 0
	ask := func(e string) (admin.DatabaseServer, error) {
		if n++; e == "mysql" && n > 3 {
			return admin.DatabaseServer{Databases: []admin.Database{{Name: "shop"}, {Name: "mysql", System: true}}}, nil
		}
		return admin.DatabaseServer{}, errors.New("it is off")
	}
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		got, err := waitDatabases(t.Context(), []string{"postgresql", "mysql"}, ask, 3*time.Second, func(string) {})
		if err != nil || len(got) != 2 || got[0].Error != "it is off" || len(got[1].Databases) != 1 || time.Since(began) > time.Minute {
			t.Errorf("%+v %v after %s", got, err, time.Since(began))
		}
		if got, err := waitDatabases(t.Context(), []string{"postgresql"}, ask, 3*time.Second, func(string) {}); err != nil || len(got) != 1 || got[0].Error != "it is off" {
			t.Errorf("none answers: %v %v", got, err)
		}
		if got, err := waitDatabases(t.Context(), nil, ask, time.Second, func(string) {}); err != nil || len(got) != 0 {
			t.Errorf("none installed: %v %v", got, err)
		}
	})
}
