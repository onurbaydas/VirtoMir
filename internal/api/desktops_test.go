package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/desktops"
	"github.com/onurbaydas/virtomir/internal/perm"
)

// deskHost gives out the machines the test server has.
type deskHost struct{ next []string }

func (h *deskHost) Machines() ([]desktops.Machine, error) {
	return []desktops.Machine{{UUID: "tmpl", Name: "win", Template: true, MemoryMiB: 1024}, {UUID: "u1", Name: "web", Running: true}, {UUID: "u2", Name: "db", Running: true}}, nil
}
func (h *deskHost) Make(context.Context, string, string, int, uint64) (string, error) {
	id := h.next[0]
	h.next = h.next[1:]
	return id, nil
}
func (h *deskHost) Start(string) error    { return nil }
func (h *deskHost) Shutdown(string) error { return nil }
func (h *deskHost) Delete(string) error   { return nil }
func (h *deskHost) MemoryMiB() uint64     { return 0 }

func TestDesktopRights(t *testing.T) {
	p, perms, srv := permServerWith(t, nil)
	svc, err := desktops.Open("", &deskHost{next: []string{"u1", "u2"}}, srv.log)
	if err != nil {
		t.Fatal(err)
	}
	srv.desktops.svc = svc
	cookies := map[string]*http.Cookie{}
	call := func(who, method, path string, body any, code int) *httptest.ResponseRecorder {
		t.Helper()
		if cookies[who] == nil {
			cookies[who] = signIn(t, p.h, who)
		}
		text := ""
		if body != nil {
			b, _ := json.Marshal(body)
			text = string(b)
		}
		return p.want(who, code, method, strings.TrimPrefix(path, "/api/v1/"), text, cookies[who], "")
	}
	pool := desktops.Pool{ID: "office", Name: "Office", Kind: desktops.Fresh, Template: "tmpl", Max: 2}
	call("view", "POST", "/api/v1/desktops/pools", pool, 403)
	call("onur", "POST", "/api/v1/desktops/pools", pool, 201)

	// Without a permission on this pool nobody but an admin gets a desktop: not with a role,
	// not with a right on the whole cluster.
	if err := perms.Create(perm.Grant{ID: perm.NewID(), Subject: perm.Subject{Kind: "user", Name: "bob"}, Rule: perm.Rule{Object: perm.Object{Kind: perm.Cluster}, Relations: []string{perm.View}}}); err != nil {
		t.Fatal(err)
	}
	call("view", "POST", "/api/v1/desktops/mine/office", nil, 403)
	call("bob", "POST", "/api/v1/desktops/mine/office", nil, 403)

	grant := perm.Grant{ID: perm.NewID(), Subject: perm.Subject{Kind: "group", Name: "web-team"}, Rule: perm.Rule{Object: srv.desktops.poolObject("office"), Relations: []string{perm.View}}}
	if err := perms.Create(grant); err != nil {
		t.Fatal(err)
	}
	if got := names(t, call("ann", "GET", "/api/v1/domains", nil, 200)); got != "" {
		t.Errorf("before she has one: %s", got)
	}
	call("ann", "GET", "/api/v1/desktops/pools", nil, 403)
	call("ann", "POST", "/api/v1/desktops/mine/office", nil, 200)
	if got := names(t, call("ann", "GET", "/api/v1/domains", nil, 200)); got != "web" {
		t.Errorf("her desktop: %s", got)
	}
	ann := auth.Identity{Name: "ann", Role: auth.Member}
	if r := srv.relations(ann, perm.Object{Kind: perm.Machine, ID: "u1"}); len(r) != 2 {
		t.Errorf("relations %v", r)
	}
	call("ann", "DELETE", "/api/v1/domains/u1", nil, 403)
	call("onur", "POST", "/api/v1/desktops/mine/office", nil, 200)
	if r := srv.relations(ann, perm.Object{Kind: perm.Machine, ID: "u2"}); len(r) != 0 {
		t.Errorf("somebody else's: %v", r)
	}
	token := ann
	token.Token = "script"
	if srv.desktops.may(token, "office") || len(srv.rulesOf(token)) != 0 {
		t.Error("a desktop is for a person, not for a program")
	}

	// Whoever may no longer use the pool may no longer open the desktop.
	if err := perms.Delete(grant.ID); err != nil {
		t.Fatal(err)
	}
	if r := srv.relations(ann, perm.Object{Kind: perm.Machine, ID: "u1"}); len(r) != 0 {
		t.Errorf("after the permission is gone: %v", r)
	}

	// The permissions of a pool go with it.
	if err := perms.Create(grant); err != nil {
		t.Fatal(err)
	}
	call("onur", "DELETE", "/api/v1/desktops/pools/office", nil, 202)
	for _, g := range perms.List() {
		if g.Object.Kind == perm.Desktops {
			t.Errorf("left: %+v", g)
		}
	}
	var out struct{ Desktops []myDesktop }
	for range 100 { // the job deletes them one by one
		out.Desktops = nil
		if err := json.Unmarshal(call("onur", "GET", "/api/v1/desktops/mine", nil, 200).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Desktops) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("still there:", out)
}
