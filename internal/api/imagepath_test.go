package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/project"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func (f *fakeBackend) ChangeMedia(uuid, target, source string) error {
	f.call("media " + uuid + " " + target)
	f.lastMedia = source
	return f.err
}

// imageHost lays out a host with two started file pools, a stopped one and files outside
// them, and returns the backend and the real (link-free) paths of interest.
type imageHost struct {
	b                                      *fakeBackend
	iso, otherISO, stoppedISO, secret, dir string
	escape, inner                          string // links inside the default pool
}

func newImageHost(t *testing.T) imageHost {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(parts ...string) string {
		p := filepath.Join(append([]string{base}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	h := imageHost{
		iso:        mk("pools", "default", "isos", "debian.iso"),
		otherISO:   mk("pools", "other", "tenant-b.qcow2"),
		stoppedISO: mk("pools", "stopped", "old.iso"),
		secret:     mk("etc", "shadow"),
		dir:        filepath.Join(base, "pools", "default", "isos"),
	}
	h.escape = filepath.Join(base, "pools", "default", "escape.iso")
	if err := os.Symlink(h.secret, h.escape); err != nil {
		t.Fatal(err)
	}
	h.inner = filepath.Join(base, "pools", "default", "latest.iso")
	if err := os.Symlink(h.iso, h.inner); err != nil {
		t.Fatal(err)
	}
	h.b = &fakeBackend{
		domains: []virt.Domain{{UUID: "u-acme", Name: "acme-web", Project: "acme"}, {UUID: "u1", Name: "web"}},
		pools: []virt.Pool{
			{Name: "default", Type: "dir", Active: true, Path: filepath.Join(base, "pools", "default")},
			{Name: "other", Type: "netfs", Active: true, Path: filepath.Join(base, "pools", "other")},
			{Name: "stopped", Type: "dir", Active: false, Path: filepath.Join(base, "pools", "stopped")},
			{Name: "lvm", Type: "logical", Active: true, Path: "/dev/vg0"},
		},
	}
	return h
}

func imageServer(t *testing.T, b Backend) *Server {
	t.Helper()
	s := newTestServer(b, &fakeLive{})
	pj, err := project.Open(filepath.Join(t.TempDir(), "projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pj.Create(project.Project{ID: "acme", Name: "Acme", StoragePools: []string{"default"},
		Members: []project.Member{{Kind: "user", Name: "ayse", Role: "admin"}}}); err != nil {
		t.Fatal(err)
	}
	s.projects = pj
	return s
}

var (
	operator = auth.Identity{Name: "ayse", Role: auth.Operator}
	anAdmin  = auth.Identity{Name: "onur", Role: auth.Admin}
)

func TestConfineImage(t *testing.T) {
	h := newImageHost(t)
	s := imageServer(t, h.b)
	cases := []struct {
		name    string
		id      auth.Identity
		project string
		path    string
		want    string // "" with ok: false means refused
		ok      bool
	}{
		{"empty ejects", operator, "", "", "", true},
		{"file in a started pool", operator, "", h.iso, h.iso, true},
		{"file in a netfs pool", operator, "", h.otherISO, h.otherISO, true},
		{"link inside the pool resolves", operator, "", h.inner, h.iso, true},
		{"messy path is cleaned", operator, "", filepath.Dir(h.dir) + "/./isos//debian.iso", h.iso, true},
		{"host file", operator, "", h.secret, "", false},
		{"system file", operator, "", "/etc/passwd", "", false},
		{"dot-dot out of the pool", operator, "", h.dir + "/../../../etc/shadow", "", false},
		{"link out of the pool", operator, "", h.escape, "", false},
		{"relative path", operator, "", "isos/debian.iso", "", false},
		{"missing file", operator, "", h.dir + "/nope.iso", "", false},
		{"a directory", operator, "", h.dir, "", false},
		{"the pool root itself", operator, "", filepath.Dir(h.dir), "", false},
		{"stopped pool", operator, "", h.stoppedISO, "", false},
		{"project pool", operator, "acme", h.iso, h.iso, true},
		{"pool outside the project", operator, "acme", h.otherISO, "", false},
		{"project anAdmin is still confined", auth.Identity{Name: "ayse", Role: auth.Viewer}, "acme", h.secret, "", false},
		{"admin names any path", anAdmin, "", h.secret, h.secret, true},
		{"admin names a device", anAdmin, "acme", "/dev/sdb", "/dev/sdb", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.confineImage(c.id, c.project, c.path)
			if c.ok {
				if err != nil || got != c.want {
					t.Fatalf("confineImage(%q) = %q, %v; want %q", c.path, got, err, c.want)
				}
				return
			}
			var he *httpError
			if err == nil || !asHTTPError(err, &he) || he.status != http.StatusUnprocessableEntity {
				t.Fatalf("confineImage(%q) = %q, %v; want a 422 refusal", c.path, got, err)
			}
		})
	}
}

func asHTTPError(err error, target **httpError) bool {
	he, ok := err.(*httpError)
	if ok {
		*target = he
	}
	return ok
}

// call runs one handler as id, the way guard hands it a request.
func callAs(id auth.Identity, h http.HandlerFunc, method, path, uuid, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if uuid != "" {
		r.SetPathValue("uuid", uuid)
	}
	r = r.WithContext(context.WithValue(r.Context(), identityKey, id))
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

func TestChangeMediaConfinesSource(t *testing.T) {
	h := newImageHost(t)
	s := imageServer(t, h.b)

	// The reported attack: an operator mounts a host file as a CD.
	rec := callAs(operator, s.changeMedia, "PUT", "/api/v1/domains/u1/media", "u1", `{"target":"sda","source":"`+h.secret+`"}`)
	if rec.Code != http.StatusUnprocessableEntity || len(h.b.calls) != 0 {
		t.Fatalf("host file: %d %s, calls %v", rec.Code, rec.Body, h.b.calls)
	}
	rec = callAs(operator, s.changeMedia, "PUT", "/api/v1/domains/u1/media", "u1", `{"target":"sda","source":"`+h.escape+`"}`)
	if rec.Code != http.StatusUnprocessableEntity || len(h.b.calls) != 0 {
		t.Fatalf("link out of the pool: %d %s, calls %v", rec.Code, rec.Body, h.b.calls)
	}
	// Another tenant's image: the machine's project only has the default pool.
	rec = callAs(operator, s.changeMedia, "PUT", "/api/v1/domains/u-acme/media", "u-acme", `{"target":"sda","source":"`+h.otherISO+`"}`)
	if rec.Code != http.StatusUnprocessableEntity || len(h.b.calls) != 0 {
		t.Fatalf("other pool for a project machine: %d %s, calls %v", rec.Code, rec.Body, h.b.calls)
	}

	// An ISO from a pool still works, written with its links resolved.
	rec = callAs(operator, s.changeMedia, "PUT", "/api/v1/domains/u-acme/media", "u-acme", `{"target":"sda","source":"`+h.inner+`"}`)
	if rec.Code != http.StatusNoContent || h.b.lastMedia != h.iso {
		t.Fatalf("pool ISO: %d %s, source %q", rec.Code, rec.Body, h.b.lastMedia)
	}
	// Ejecting needs no file.
	rec = callAs(operator, s.changeMedia, "PUT", "/api/v1/domains/u1/media", "u1", `{"target":"sda","source":""}`)
	if rec.Code != http.StatusNoContent || h.b.lastMedia != "" {
		t.Fatalf("eject: %d %s, source %q", rec.Code, rec.Body, h.b.lastMedia)
	}
	// An anAdmin may still name any file.
	rec = callAs(anAdmin, s.changeMedia, "PUT", "/api/v1/domains/u1/media", "u1", `{"target":"sda","source":"`+h.secret+`"}`)
	if rec.Code != http.StatusNoContent || h.b.lastMedia != h.secret {
		t.Fatalf("admin: %d %s, source %q", rec.Code, rec.Body, h.b.lastMedia)
	}
}

func TestAttachDiskConfinesPath(t *testing.T) {
	h := newImageHost(t)
	s := imageServer(t, h.b)

	// A project anAdmin is an anAdmin on the project's machines only (effectiveRole), not on the host.
	rec := callAs(operator, s.attachDisk, "POST", "/api/v1/domains/u-acme/disks", "u-acme", `{"device":"disk","path":"`+h.secret+`"}`)
	if rec.Code != http.StatusUnprocessableEntity || len(h.b.calls) != 0 {
		t.Fatalf("host file: %d %s, calls %v", rec.Code, rec.Body, h.b.calls)
	}
	rec = callAs(operator, s.attachDisk, "POST", "/api/v1/domains/u-acme/disks", "u-acme", `{"device":"cdrom","path":"`+h.inner+`"}`)
	if rec.Code != http.StatusCreated || h.b.lastDisk.Path != h.iso {
		t.Fatalf("pool ISO: %d %s, path %q", rec.Code, rec.Body, h.b.lastDisk.Path)
	}
	// A new volume in a pool names no file and is not touched.
	rec = callAs(operator, s.attachDisk, "POST", "/api/v1/domains/u-acme/disks", "u-acme", `{"device":"disk","pool":"default","sizeGiB":1}`)
	if rec.Code != http.StatusCreated || h.b.lastDisk.Path != "" || h.b.lastDisk.Pool != "default" {
		t.Fatalf("new volume: %d %s, spec %+v", rec.Code, rec.Body, h.b.lastDisk)
	}
}

func TestCreateDomainConfinesFiles(t *testing.T) {
	h := newImageHost(t)
	s := imageServer(t, h.b)
	for _, field := range []string{"diskPath", "baseImage", "iso", "driverIso"} {
		body := `{"name":"x","vcpus":1,"memoryMiB":512,"` + field + `":"` + h.secret + `"}`
		rec := callAs(operator, s.createDomain, "POST", "/api/v1/domains?wait=true", "", body)
		if rec.Code != http.StatusUnprocessableEntity || len(h.b.calls) != 0 {
			t.Fatalf("%s: %d %s, calls %v", field, rec.Code, rec.Body, h.b.calls)
		}
	}
	// The files are written resolved, and a project's machine only takes its project's pools.
	body := `{"name":"x","vcpus":1,"memoryMiB":512,"project":"acme","iso":"` + h.otherISO + `"}`
	if rec := callAs(operator, s.createDomain, "POST", "/api/v1/domains?wait=true", "", body); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("pool outside the project: %d %s", rec.Code, rec.Body)
	}
	body = `{"name":"x","vcpus":1,"memoryMiB":512,"iso":"` + h.inner + `"}`
	if rec := callAs(anAdmin, s.createDomain, "POST", "/api/v1/domains?wait=true", "", body); rec.Code >= 300 || h.b.lastCreate.ISO != h.inner {
		t.Fatalf("admin: %d %s, iso %q", rec.Code, rec.Body, h.b.lastCreate.ISO)
	}
}
