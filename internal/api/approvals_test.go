package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/approval"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const heldUUID = "11111111-2222-3333-4444-555555555555"

type anyAuthn struct{}

func (anyAuthn) Authenticate(context.Context, string, string) error { return nil }

type approvalRig struct {
	t      *testing.T
	h      http.Handler
	a      *approvalsAPI
	log    *activity.Log
	tokens *auth.Tokens
	mu     sync.Mutex
	roles  map[string]auth.Role
	ran    []string // who did what
}

func (g *approvalRig) role(u string, r auth.Role) { g.mu.Lock(); g.roles[u] = r; g.mu.Unlock() }
func (g *approvalRig) done() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string{}, g.ran...)
}

func newApprovalRig(t *testing.T) *approvalRig {
	t.Helper()
	g := &approvalRig{t: t, roles: map[string]auth.Role{"ada": auth.Admin, "bo": auth.Admin, "op": auth.Operator, "view": auth.Viewer}}
	m := auth.New(anyAuthn{}, func(u string) auth.Role { g.mu.Lock(); defer g.mu.Unlock(); return g.roles[u] })
	g.tokens, _ = auth.OpenTokens("")
	g.log, _ = activity.Open("")
	perms, _ := perm.Open("")
	s := NewServer(Options{Backend: &fakeBackend{domains: []virt.Domain{{UUID: heldUUID, Name: "db"}}}, Live: &fakeLive{}, Auth: m, Tokens: g.tokens, Activity: g.log, Perms: perms,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	mux := newRouteMux()
	s.authRoutes(mux)
	s.accessRoutes(mux)
	s.permissionRoutes(mux)
	mux.HandleFunc("DELETE /api/v1/domains/{uuid}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.ran = append(g.ran, identity(r).Name+" "+r.PathValue("uuid")+" "+r.URL.RawQuery)
		g.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	g.a = newApprovalsAPI(s, mux)
	g.a.admins = func() []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		var out []string
		for u, r := range g.roles {
			if r >= auth.Admin {
				out = append(out, u)
			}
		}
		return out
	}
	g.a.routes(mux)
	g.h = secureHeaders(s.guard(s.trace(s.replay(g.a.wrap(mux)))))
	return g
}

func (g *approvalRig) call(who *http.Cookie, want int, method, path, body string, hdr ...string) map[string]any {
	g.t.Helper()
	rec := do(g.h, method, path, body, who, hdr...)
	if rec.Code != want {
		g.t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func (g *approvalRig) on(c *http.Cookie) {
	g.t.Helper()
	g.call(c, 200, "PUT", "/api/v1/approvals/policy", `{"enabled":true,"kinds":["machine","access"],"hours":4}`)
}

func (g *approvalRig) held(c *http.Cookie, path string, hdr ...string) (id, answer string) {
	g.t.Helper()
	id = g.call(c, http.StatusPreconditionRequired, "DELETE", path, "", hdr...)["approval"].(string)
	q, _ := g.a.store.Get(id)
	return id, `{"fingerprint":"` + q.Fingerprint + `","reason":"checked with the team"}`
}

func TestApprovalHoldsAndRunsOnce(t *testing.T) {
	g := newApprovalRig(t)
	ada, bo := signIn(t, g.h, "ada"), signIn(t, g.h, "bo")
	path := "/api/v1/domains/" + heldUUID
	g.call(ada, 204, "DELETE", path, "") // off: as ever
	g.on(ada)
	for _, p := range []string{path, "/api/v1/%64omains/" + heldUUID, "/api/v1/hosts/local/../../domains/" + heldUUID} {
		rec := do(g.h, "DELETE", p, "", ada)
		if rec.Code < 300 {
			t.Errorf("%s ran: %d", p, rec.Code)
		}
	}
	id, answer := g.held(ada, path+"?storage=remove")
	if n := len(g.done()); n != 1 {
		t.Fatalf("ran while held: %v", g.done())
	}
	base := "/api/v1/approvals/" + id
	g.call(ada, 409, "POST", base+"/approve", answer)                   // nobody their own
	g.call(bo, 409, "POST", base+"/approve", `{"fingerprint":"other"}`) // only what was shown
	var wg sync.WaitGroup
	codes := make(chan int, 10)
	for range 10 {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- do(g.h, "POST", base+"/approve", answer, bo).Code }()
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		if c == 200 {
			ok++
		}
	}
	if ran := g.done(); ok != 1 || len(ran) != 2 || ran[1] != "ada "+heldUUID+" storage=remove" {
		t.Errorf("%d approvals worked, ran %v", ok, ran)
	}
	if v := g.call(bo, 200, "GET", base, ""); v["state"] != "done" || v["object"] != "db" {
		t.Errorf("after: %v", v)
	}
	found := false
	for _, e := range g.log.List(50, activity.Filter{}) {
		found = found || e.User == "ada" && strings.Contains(e.Detail, "approved by bo")
	}
	if !found {
		t.Error("the activity log does not say who approved")
	}
	// The rules themselves are held, too.
	off := g.call(ada, 428, "PUT", "/api/v1/approvals/policy", `{"enabled":false,"kinds":[]}`)["approval"].(string)
	q, _ := g.a.store.Get(off)
	defer func() {
		g.call(bo, 200, "POST", "/api/v1/approvals/"+off+"/approve", `{"fingerprint":"`+q.Fingerprint+`"}`)
		g.call(ada, 204, "DELETE", path, "")
	}()
	g.call(ada, 400, "PUT", "/api/v1/approvals/policy", `{"enabled":true,"Enabled":false}`)
}

func TestApprovalRightsAreTheOnesOfNow(t *testing.T) {
	g := newApprovalRig(t)
	ada, bo, op := signIn(t, g.h, "ada"), signIn(t, g.h, "bo"), signIn(t, g.h, "op")
	g.on(ada)
	path := "/api/v1/domains/" + heldUUID
	id, answer := g.held(ada, path)
	g.call(op, 403, "POST", "/api/v1/approvals/"+id+"/approve", answer)
	g.role("ada", auth.Viewer)
	if v := g.call(bo, 200, "POST", "/api/v1/approvals/"+id+"/approve", answer); v["state"] != "failed" {
		t.Errorf("ran for somebody who is no admin any more: %v", v)
	}
	g.role("ada", auth.Admin)

	// A token that was revoked while its request waited, and one that tries to approve.
	owner := func(n string) auth.Identity { return auth.Identity{Name: n, Role: auth.Admin} }
	secret, _, err := g.tokens.Create(owner("ada"), "ci", auth.Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id, answer = g.held(nil, path, "Authorization", "Bearer "+secret)
	bos, _, _ := g.tokens.Create(owner("bo"), "bot", auth.Admin, time.Hour)
	g.call(nil, 403, "POST", "/api/v1/approvals/"+id+"/approve", answer, "Authorization", "Bearer "+bos)
	for _, k := range g.tokens.List("ada") {
		_ = g.tokens.Revoke(owner("ada"), k.ID)
	}
	if v := g.call(bo, 200, "POST", "/api/v1/approvals/"+id+"/approve", answer); v["state"] != "failed" || len(g.done()) != 0 {
		t.Errorf("a revoked token ran: %v %v", v, g.done())
	}
	// An approver who lost the role a moment ago.
	id, answer = g.held(ada, path)
	g.role("bo", auth.Viewer)
	g.call(bo, 403, "POST", "/api/v1/approvals/"+id+"/approve", answer)
}

func TestApprovalBreakGlassAndSingleAdmin(t *testing.T) {
	g := newApprovalRig(t)
	ada, bo := signIn(t, g.h, "ada"), signIn(t, g.h, "bo")
	g.role("bo", auth.Viewer)
	g.call(ada, 422, "PUT", "/api/v1/approvals/policy", `{"enabled":true,"kinds":["machine"],"hours":4}`)
	g.role("bo", auth.Admin)
	bo = signIn(t, g.h, "bo")
	g.on(ada)
	id, _ := g.held(ada, "/api/v1/domains/"+heldUUID)
	q, _ := g.a.store.Get(id)
	base := "/api/v1/approvals/" + id
	g.call(ada, 422, "POST", base+"/break-glass", `{"fingerprint":"`+q.Fingerprint+`","reason":"now"}`)
	if v := g.call(ada, 200, "POST", base+"/break-glass", `{"fingerprint":"`+q.Fingerprint+`","reason":"the site is down, nobody answers"}`); v["glass"] != true || v["state"] != "done" || len(g.done()) != 1 {
		t.Errorf("break glass: %v", v)
	}
	g.call(ada, 409, "POST", base+"/acknowledge", `{}`)
	g.call(bo, 200, "POST", base+"/acknowledge", `{}`)
}

func TestApprovalKindsAreRoutes(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	var all strings.Builder
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			raw, _ := os.ReadFile(f)
			all.Write(raw)
		}
	}
	for _, p := range approval.Patterns() {
		// The table in servercalls.go leaves the start of the path away.
		if !strings.Contains(all.String(), `"`+p+`"`) && !strings.Contains(all.String(), `"`+strings.Replace(p, "/api/v1/servers/{server}", "", 1)+`"`) {
			t.Errorf("no route %s", p)
		}
	}
}

func TestTimedAccess(t *testing.T) {
	g := newApprovalRig(t)
	ada, view := signIn(t, g.h, "ada"), signIn(t, g.h, "view")
	at := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	body := func(kind, until string) string {
		return `{"subject":{"kind":"user","name":"view"},"object":{"kind":"` + kind + `","id":"` + heldUUID + `"},"relations":["can_operate"],"until":"` + until + `"}`
	}
	g.call(ada, 422, "POST", "/api/v1/access/timed", body("cluster", at(time.Hour)))
	g.call(ada, 422, "POST", "/api/v1/access/timed", body("machine", at(40*24*time.Hour)))
	g.call(view, 403, "POST", "/api/v1/access/timed", body("machine", at(time.Hour)))
	v := g.call(ada, 201, "POST", "/api/v1/access/timed", body("machine", at(time.Hour)))
	if l := g.call(view, 200, "GET", "/api/v1/access/timed", ""); len(l["timed"].([]any)) != 1 {
		t.Errorf("own rights: %v", l)
	}
	if err := g.a.s.perms.Create(perm.Grant{ID: perm.TimedID(time.Now().Add(-time.Second)), Subject: perm.Subject{Kind: "user", Name: "view"}, Rule: perm.Rule{Object: perm.Object{Kind: "machine", ID: heldUUID}, Relations: []string{perm.Edit}}}); err != nil {
		t.Fatal(err)
	}
	g.a.sweep()
	if l := g.a.s.perms.List(); len(l) != 1 || l[0].ID != v["id"] {
		t.Errorf("after the sweep: %v", l)
	}

	// Asked for, straight at the handlers: the role table opens this with the wiring.
	as := func(name string, role auth.Role, f http.HandlerFunc, body string, kv ...string) int {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r = r.WithContext(contextWith(r, auth.Identity{Name: name, Role: role}))
		for i := 0; i+1 < len(kv); i += 2 {
			r.SetPathValue(kv[i], kv[i+1])
		}
		w := httptest.NewRecorder()
		f(w, r)
		return w.Code
	}
	ask := `{"object":{"kind":"machine","id":"` + heldUUID + `"},"relations":["can_console"],"minutes":60,"reason":"update"}`
	if c := as("ada", auth.Admin, g.a.askForAccess, ask); c != 201 {
		t.Fatalf("ask: %d", c)
	}
	id := g.a.asks.all()[0].ID
	if c := as("ada", auth.Admin, g.a.answerAccess, "", "id", id, "answer", "give"); c != 409 {
		t.Errorf("answered their own: %d", c)
	}
	if c := as("view", auth.Viewer, g.a.answerAccess, "", "id", id, "answer", "give"); c != 403 {
		t.Errorf("a viewer gave rights: %d", c)
	}
	if c := as("bo", auth.Admin, g.a.answerAccess, "", "id", id, "answer", "give"); c != 200 {
		t.Errorf("give: %d", c)
	}
	if c := as("bo", auth.Admin, g.a.answerAccess, "", "id", id, "answer", "give"); c != 404 {
		t.Errorf("given twice: %d", c)
	}
}

func contextWith(r *http.Request, id auth.Identity) context.Context {
	return context.WithValue(r.Context(), identityKey, id)
}
