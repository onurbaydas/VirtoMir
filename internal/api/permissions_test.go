package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/objstore"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/project"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// TestRolesOfNewerRoutes: whatever changes the host, or shows a secret, is for admins.
func TestRolesOfNewerRoutes(t *testing.T) {
	const a, o, v = auth.Admin, auth.Operator, auth.Viewer
	for route, want := range map[string]auth.Role{
		"GET s3/endpoint": a, "PUT s3/endpoint": a, "GET s3/buckets": v, "POST s3/buckets": a, "DELETE s3/buckets/b": a,
		"GET clouds": a, "PUT clouds": a, "DELETE clouds/x": a, "POST domains/u1/copy-to-cloud": a, "POST domains/u1/copy-to-hypervisor": a, "POST imports/bundles": a,
		"GET domains/u1/container": v, "PUT domains/u1/container": a, "GET domains/u1/container/log": o,
		"GET port-forwards": v, "POST port-forwards": a, "PUT port-forwards/1": a, "DELETE port-forwards/1": a, "PUT dns-zone": a,
		"POST network-acls": a, "PUT network-acls/1/machines/u1": a, "DELETE network-acls/1/machines/u1": a,
		"GET permissions": a, "POST permissions": a, "GET permissions/subjects": a, "GET account/access": v,
		"POST profiles": a, "POST profiles/1/apply": a, "PUT domains/u1/profiles": a,
		"GET host/snmp": a, "PUT host/snmp": a,
		"GET storage/zfs/replicas": v, "POST storage/zfs/replicas/u1/start": a, "POST storage/zfs/replicas/u1/reverse": a,
		"GET domains/u1/backup-sessions/s/disks/vda/data": a, "POST domains/u1/backup-sessions": a, "POST restore-sessions": a, "GET restore-sessions/s": a,
		"GET domains/u1/export": a, "GET archives": a, "GET remotes": a, "POST remotes": a, "GET offsite/key": a,
	} {
		method, path, _ := strings.Cut(route, " ")
		if got := requiredRole(method, "/api/v1/"+path); got != want {
			t.Errorf("%s needs %s, want %s", route, got, want)
		}
	}
}

type permAPI struct {
	t *testing.T
	h http.Handler
	b *projectBackend
}

func (p permAPI) want(who string, code int, method, path, body string, ck *http.Cookie, bearer string) *httptest.ResponseRecorder {
	p.t.Helper()
	var head []string
	if bearer != "" {
		head = []string{"Authorization", "Bearer " + bearer}
	}
	rec := do(p.h, method, "/api/v1/"+path, body, ck, head...)
	if code == 0 && rec.Code < 300 || rec.Code == code { // 0: any success
		return rec
	}
	p.t.Errorf("%s %s %s: %d %s, want %d", who, method, path, rec.Code, rec.Body, code)
	return rec
}

func permServer(t *testing.T) (permAPI, *perm.Store) {
	t.Helper()
	p, perms, _ := permServerWith(t, nil)
	return p, perms
}

func permServerWith(t *testing.T, hv *hypervisors.Manager) (permAPI, *perm.Store, *Server) {
	t.Helper()
	dir := t.TempDir()
	perms, err := perm.Open(filepath.Join(dir, "permissions.json"))
	if err != nil {
		t.Fatal(err)
	}
	pj, err := project.Open(filepath.Join(dir, "projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pj.Create(project.Project{ID: "dev", Name: "Dev", Members: []project.Member{{Kind: "user", Name: "dev-op", Role: "operator"}, {Kind: "user", Name: "dev-view", Role: "viewer"}}}); err != nil {
		t.Fatal(err)
	}
	clouds, err := imports.OpenAccounts(filepath.Join(dir, "clouds"))
	if err != nil {
		t.Fatal(err)
	}
	ends, err := sharedstore.Open[objstore.Endpoint]("endpoint", filepath.Join(dir, "s3.json"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := sharedstore.Open[objstore.Bucket]("bucket", filepath.Join(dir, "buckets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := clouds.Put(imports.Cloud{Name: "prod", Kind: imports.AWS, Region: "eu-central-1", ID: "AKID", Secret: "cloud-secret"}); err != nil {
		t.Fatal(err)
	}
	buckets := &objstore.Store{Endpoints: ends, Buckets: list}
	_ = buckets.Endpoints.Create(objstore.Endpoint{Kind: objstore.Plain, URL: "https://s3.example", AccessKey: "adm", SecretKey: "endpoint-secret"})
	_ = buckets.Buckets.Create(objstore.Bucket{Name: "dev-files", Project: "dev", AccessKey: "AK", SecretKey: "bucket-secret"})
	b := &projectBackend{&fakeBackend{domains: []virt.Domain{
		{UUID: "u1", Name: "web", VCPUs: 2}, {UUID: "u2", Name: "db", VCPUs: 4}, {UUID: "u3", Name: "ci", Project: "dev", VCPUs: 1}}}, map[string]string{}}
	groups := func(u string) []string {
		if u == "ann" {
			return []string{"web-team"}
		}
		return nil
	}
	authn := memberStubAuthn{}
	for _, u := range []string{"onur", "view", "ann", "bob", "dev-op", "dev-view", "nobody"} {
		authn[u] = "pw"
	}
	roleOf := RoleOfWithProjects(func(u string) auth.Role { return map[string]auth.Role{"onur": auth.Admin, "view": auth.Viewer}[u] }, pj, perms, groups)
	tokens, _ := auth.OpenTokens("")
	log, _ := activity.Open("")
	srv := NewServer(Options{Backend: b, Live: &fakeLive{}, Hypervisors: hv, Auth: auth.New(authn, roleOf), Tokens: tokens, Activity: log, Projects: pj, Perms: perms, Clouds: clouds, Buckets: buckets,
		GroupsOf: groups, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return permAPI{t, srv.Handler(), b}, perms, srv
}

func names(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct{ Domains []virt.Domain }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	var s []string
	for _, d := range out.Domains {
		s = append(s, d.Name)
	}
	return strings.Join(s, " ")
}

func TestObjectPermissions(t *testing.T) {
	p, perms := permServer(t)
	onur, view := signIn(t, p.h, "onur"), signIn(t, p.h, "view")
	if rec := do(p.h, "POST", "/api/v1/auth/login", `{"user":"ann","password":"pw"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("somebody without any permission signs in: %d", rec.Code)
	}
	grant := func(body string) {
		p.want("admin", http.StatusCreated, "POST", "permissions", body, onur, "")
	}
	grant(`{"subject":{"kind":"group","name":"web-team"},"object":{"kind":"machine","id":"u1"},"relations":["can_operate"]}`)
	grant(`{"subject":{"kind":"user","name":"bob"},"object":{"kind":"machine","id":"u2"},"relations":["can_console"]}`)
	p.want("admin", http.StatusUnprocessableEntity, "POST", "permissions", `{"subject":{"kind":"user","name":"bob"},"object":{"kind":"machine","id":"u2"},"relations":["root"]}`, onur, "")
	p.want("viewer", http.StatusForbidden, "POST", "permissions", `{"subject":{"kind":"user","name":"view"},"object":{"kind":"cluster"},"relations":["can_edit"]}`, view, "")
	p.want("viewer", http.StatusForbidden, "GET", "permissions", "", view, "")

	ann, bob := signIn(t, p.h, "ann"), signIn(t, p.h, "bob")
	if got := names(t, p.want("ann", 200, "GET", "domains", "", ann, "")); got != "web" {
		t.Errorf("ann sees %q", got)
	}
	p.want("ann", http.StatusAccepted, "POST", "domains/u1/actions/start", "", ann, "")
	for _, r := range []string{"POST domains/u2/actions/start", "GET domains/u2", "DELETE domains/u1", "PUT domains/u1/xml", "GET domains/u1/console/vnc", "GET domains/u1/export",
		"GET host", "GET activity", "POST domains", "PUT domains/u1/autostart", "POST domains/u1/copy-to-cloud", "GET clouds", "GET s3/endpoint", "GET domains/u1/guest/files", "POST port-forwards", "PUT domains/u1/container"} {
		m, path, _ := strings.Cut(r, " ")
		p.want("ann", http.StatusForbidden, m, path, "{}", ann, "")
	}
	// Who may only open the console sees the name and the state, and nothing else of the machine.
	rec := p.want("bob", 200, "GET", "domains", "", bob, "")
	if names(t, rec) != "db" || strings.Contains(rec.Body.String(), `"vcpus":4`) {
		t.Errorf("bob sees %s", rec.Body)
	}
	p.want("bob", http.StatusForbidden, "GET", "domains/u2", "", bob, "")
	p.want("bob", http.StatusForbidden, "POST", "domains/u2/actions/start", "", bob, "")
	if rec := do(p.h, "GET", "/api/v1/domains/u2/console/vnc", "", bob); rec.Code == http.StatusForbidden {
		t.Errorf("bob's console: %d %s", rec.Code, rec.Body)
	}
	// Paths that step out of the object do not get past the check.
	for _, path := range []string{"domains/u1/../u2/actions/start", "domains/u1%2F..%2Fu2/actions/start", "domains/u1/snapshots//revert"} {
		if rec := do(p.h, "POST", "/api/v1/"+path, "{}", ann); rec.Code < 300 {
			t.Errorf("ann POST %s: %d", path, rec.Code)
		}
	}
	// The same subject and object again is a change, and a deleted permission ends at once.
	p.want("admin", 0, "POST", "permissions", `{"subject":{"kind":"user","name":"bob"},"object":{"kind":"machine","id":"u2"},"relations":["can_view","can_delete"]}`, onur, "")
	if n := len(perms.List()); n != 2 {
		t.Errorf("%d permissions", n)
	}
	for _, g := range perms.List() {
		if g.Subject.Name == "web-team" {
			p.want("admin", http.StatusNoContent, "DELETE", "permissions/"+g.ID, "", onur, "")
		}
	}
	if rec := do(p.h, "POST", "/api/v1/domains/u1/actions/start", "", ann); rec.Code < 400 {
		t.Errorf("a permission that is gone still works: %d", rec.Code)
	}
}

func TestScopedTokens(t *testing.T) {
	p, _ := permServer(t)
	onur, dev := signIn(t, p.h, "onur"), signIn(t, p.h, "dev-op")
	token := func(ck *http.Cookie, body string) string {
		t.Helper()
		var out struct{ Secret string }
		_ = json.Unmarshal(p.want("owner", http.StatusCreated, "POST", "tokens", body, ck, "").Body.Bytes(), &out)
		return out.Secret
	}
	one := token(onur, `{"name":"one","scope":[{"object":{"kind":"machine","id":"u1"},"relations":["can_operate"]}]}`)
	if got := names(t, p.want("token", 200, "GET", "domains", "", nil, one)); got != "web" {
		t.Errorf("the token sees %q", got)
	}
	p.want("token", http.StatusAccepted, "POST", "domains/u1/actions/start", "", nil, one)
	for _, r := range []string{"POST domains/u2/actions/start", "DELETE domains/u1", "GET permissions", "GET host", "GET clouds", "GET s3/buckets/dev-files/key", "PUT domains/u1/xml", "POST tokens"} {
		m, path, _ := strings.Cut(r, " ")
		if rec := do(p.h, m, "/api/v1/"+path, "{}", nil, "Authorization", "Bearer "+one); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("the token may %s: %d %s", r, rec.Code, rec.Body)
		}
	}
	// A backup token reads disks and does nothing else.
	backup := token(onur, `{"name":"bk","role":"backup"}`)
	if rec := do(p.h, "GET", "/api/v1/domains/u1/backup-sessions", "", nil, "Authorization", "Bearer "+backup); rec.Code == http.StatusForbidden {
		t.Errorf("the backup token: %d %s", rec.Code, rec.Body)
	}
	p.want("backup token", http.StatusForbidden, "POST", "domains/u1/actions/start", "", nil, backup)
	p.want("backup token", http.StatusForbidden, "DELETE", "domains/u1", "", nil, backup)
	// A scope gives nothing its owner does not have.
	more := token(dev, `{"name":"more","scope":[{"object":{"kind":"cluster"},"relations":["can_view","can_operate","can_delete"]}]}`)
	if got := names(t, p.want("dev's token", 200, "GET", "domains", "", nil, more)); got != "ci" {
		t.Errorf("dev's token sees %q", got)
	}
	p.want("dev's token", http.StatusAccepted, "POST", "domains/u3/actions/start", "", nil, more)
	p.want("dev's token", http.StatusForbidden, "POST", "domains/u1/actions/start", "", nil, more)
	p.want("dev's token", http.StatusForbidden, "DELETE", "domains/u3", "", nil, more)
}

func TestSecretsStayInside(t *testing.T) {
	p, _ := permServer(t)
	onur, view, devOp, devView := signIn(t, p.h, "onur"), signIn(t, p.h, "view"), signIn(t, p.h, "dev-op"), signIn(t, p.h, "dev-view")
	for _, path := range []string{"clouds", "s3/endpoint", "s3/buckets"} {
		if b := p.want("admin", 200, "GET", path, "", onur, "").Body.String(); strings.Contains(b, "-secret") {
			t.Errorf("%s shows a secret: %s", path, b)
		}
	}
	if b := p.want("admin", 200, "GET", "s3/buckets/dev-files/key", "", onur, "").Body.String(); !strings.Contains(b, "bucket-secret") {
		t.Error(b)
	}
	if b := p.want("viewer", 200, "GET", "s3/buckets", "", view, "").Body.String(); strings.Contains(b, "dev-files") {
		t.Errorf("a viewer outside the project: %s", b)
	}
	p.want("viewer", http.StatusNotFound, "GET", "s3/buckets/dev-files/key", "", view, "")
	for who, ck := range map[string]*http.Cookie{"project viewer": devView, "project operator": devOp} {
		rec := do(p.h, "GET", "/api/v1/s3/buckets/dev-files/key", "", ck)
		if ok := rec.Code == 200; ok != (who == "project operator") {
			t.Errorf("%s asks for the bucket's key: %d %s", who, rec.Code, rec.Body)
		}
	}
}
