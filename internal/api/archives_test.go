package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/archive"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/remotes"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// archiveBackend sends big archives and remembers what it got.
type archiveBackend struct {
	poolBackend
	size   int // bytes an export sends
	broken error
	got    int
	opts   virt.ArchiveImport
	refuse error // what an import answers after its first bytes
}

func (b *archiveBackend) ExportMachine(_ context.Context, _ string, w io.Writer, report func(string)) error {
	report("Copying")
	for n := 0; n < b.size; n += 1 << 20 {
		if _, err := w.Write(make([]byte, 1<<20)); err != nil {
			return err
		}
	}
	return b.broken
}
func (b *archiveBackend) ExportToPool(context.Context, string, string, func(string)) (string, error) {
	return "web" + archive.Ext, nil
}
func (b *archiveBackend) CheckArchive(r io.Reader) (virt.ArchiveCheck, error) {
	raw, _ := io.ReadAll(r)
	return virt.ArchiveCheck{Manifest: archive.Manifest{Name: string(raw)}}, nil
}
func (b *archiveBackend) ImportArchive(_ context.Context, r io.Reader, o virt.ArchiveImport, _ func(string)) (virt.ArchiveResult, error) {
	b.opts = o
	if b.refuse != nil {
		_, _ = io.CopyN(io.Discard, r, 1000)
		return virt.ArchiveResult{}, b.refuse
	}
	n, err := io.Copy(io.Discard, r)
	b.got = int(n)
	return virt.ArchiveResult{UUID: "u-new", Name: o.Name, Notes: []string{"A note."}}, err
}
func (b *archiveBackend) OpenArchive(_, volume string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(volume)), nil
}
func (b *archiveBackend) NetworksOf(string) (string, []string, error) {
	return "web", []string{"network:lan"}, nil
}
func (b *archiveBackend) ListNetworks() ([]virt.VNetwork, error) {
	return []virt.VNetwork{{Name: "default", Active: true}, {Name: "off"}}, nil
}

func archiveNode(t *testing.T, name string) (*testNode, *archiveBackend) {
	t.Helper()
	n := newTestNode(t, name, nil)
	b := &archiveBackend{}
	b.pools = []virt.Pool{{Name: "default", Active: true, Type: "dir", AvailableBytes: 9}, {Name: "rbd", Active: true, Type: "rbd"}}
	b.volumes = map[string][]virt.Volume{"default": {{Name: "db" + archive.Ext, AllocationBytes: 5}, {Name: "x.iso"}}}
	n.api.backend = b
	var err error
	if n.api.tokens, err = auth.OpenTokens(filepath.Join(t.TempDir(), "tokens.json")); err != nil {
		t.Fatal(err)
	}
	if n.api.remotes, err = remotes.Open(filepath.Join(t.TempDir(), "remotes.json")); err != nil {
		t.Fatal(err)
	}
	return n, b
}

func TestCopyToAnotherInstallation(t *testing.T) {
	a, from := archiveNode(t, "here")
	b, to := archiveNode(t, "there")
	admin := a.signIn(t, "onur")
	token, _, err := b.api.tokens.Create(auth.Identity{Name: "onur", Role: auth.Admin}, "copy", auth.Admin, 0)
	if err != nil {
		t.Fatal(err)
	}
	weak, _, _ := b.api.tokens.Create(auth.Identity{Name: "onur", Role: auth.Admin}, "read", auth.Viewer, 0)

	put := func(token, fp string) (*http.Response, string) {
		raw, _ := json.Marshal(remotes.Remote{Name: "Lab", URL: b.url, Token: token, Fingerprint: fp})
		return admin.req("PUT", "/api/v1/remotes", string(raw))
	}
	resp, body := put(token, "")
	var unknown struct{ Fingerprint string }
	_ = json.Unmarshal([]byte(body), &unknown)
	if resp.StatusCode != http.StatusConflict || len(unknown.Fingerprint) != 64 {
		t.Fatalf("an unknown certificate: %d %s", resp.StatusCode, body)
	}
	if resp, body = put(weak, unknown.Fingerprint); resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "needs admin") {
		t.Fatalf("a viewer's token: %d %s", resp.StatusCode, body)
	}
	if resp, body = put("wrong", unknown.Fingerprint); !strings.Contains(body, "does not accept the API token") {
		t.Fatalf("a wrong token: %d %s", resp.StatusCode, body)
	}
	if resp, body = put(token, unknown.Fingerprint); resp.StatusCode != http.StatusOK || strings.Contains(body, token) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp, body = put(remotes.Secret, unknown.Fingerprint); resp.StatusCode != http.StatusOK {
		t.Fatalf("the stored token: %d %s", resp.StatusCode, body)
	}

	_, body = admin.req("GET", "/api/v1/remotes/Lab/targets?machine=u", "")
	for _, want := range []string{`"host":"there"`, `"networks":["network:default"]`, `"missing":["network:lan"]`, `"volume":"db.vm.tar.zst","sizeBytes":5`} {
		if !strings.Contains(body, want) {
			t.Errorf("targets lack %s: %s", want, body)
		}
	}
	if strings.Contains(body, "rbd") {
		t.Error("offers a pool it cannot write to")
	}

	copyTo := func(opts string) (int, jobs.Job, string) {
		resp, body := admin.req("POST", "/api/v1/domains/u/copy-to", `{"remote":"Lab","options":`+opts+`}`)
		var j jobs.Job
		if resp.StatusCode == http.StatusAccepted {
			_ = json.Unmarshal([]byte(body), &j)
			for j.State == jobs.Running {
				time.Sleep(5 * time.Millisecond)
				j, _ = a.api.jobs.Get(j.ID)
			}
		}
		return resp.StatusCode, j, body
	}
	if code, _, body := copyTo(`{"pool":"default"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "network:lan") {
		t.Fatalf("a missing network: %d %s", code, body)
	}
	if code, _, body := copyTo(`{"pool":"rbd","networks":{"network:lan":"none"}}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("a wrong pool: %d %s", code, body)
	}
	from.size = 100 << 20
	const good = `{"pool":"default","networks":{"network:lan":"network:default"}}`
	if _, j, body := copyTo(good); j.State != jobs.Succeeded || to.got != from.size || to.opts.Name != "web" || to.opts.Networks["network:lan"] != "network:default" || !strings.Contains(j.Result, "A note.") {
		t.Fatalf("%s %+v, %d bytes arrived", body, j, to.got)
	}
	// The other side's reason is what the user reads, though it stops in the middle.
	to.refuse = &virt.OperationError{Message: "The pool is full."}
	if _, j, _ := copyTo(good); j.State != jobs.Failed || !strings.Contains(j.Message, "The pool is full.") {
		t.Fatalf("refused there: %+v", j)
	}
	to.refuse, from.broken = nil, errors.New("disk vda has bad sectors")
	if _, j, _ := copyTo(good); j.State != jobs.Failed || !strings.Contains(j.Message, "bad sectors") {
		t.Fatalf("failed here: %+v", j)
	}

	// Downloads: whole, or visibly broken; not for others.
	from.broken = nil
	resp, body = admin.req("GET", "/api/v1/domains/u/export", "")
	if resp.StatusCode != http.StatusOK || len(body) != from.size || !strings.Contains(resp.Header.Get("Content-Disposition"), `"web.vm.tar.zst"`) {
		t.Fatalf("download: %d, %d bytes", resp.StatusCode, len(body))
	}
	from.broken = errors.New("x")
	req, _ := http.NewRequest("GET", a.url+"/api/v1/domains/u/export", nil)
	req.AddCookie(admin.cookie)
	resp, err = admin.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Fatal("a broken download ended as if it were whole")
	}
	op := a.signIn(t, "op")
	for _, c := range [][2]string{{"GET", "/api/v1/domains/u/export"}, {"GET", "/api/v1/archives"}, {"GET", "/api/v1/remotes"}, {"POST", "/api/v1/domains/import-archive"}, {"POST", "/api/v1/domains/u/copy-to"}} {
		if resp, _ := op.req(c[0], c[1], "{}"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("an operator may %s %s: %d", c[0], c[1], resp.StatusCode)
		}
	}
	if resp, _ := admin.req("DELETE", "/api/v1/remotes/Lab", ""); resp.StatusCode != http.StatusNoContent {
		t.Fatal(resp.StatusCode)
	}
}

func TestImportArchiveRequests(t *testing.T) {
	n, b := archiveNode(t, "here")
	admin := n.signIn(t, "onur")
	resp, body := admin.req("POST", "/api/v1/domains/import-archive?options="+`%7B%22name%22:%22db%22,%22pool%22:%22default%22%7D`, strings.Repeat("x", 5000), "Content-Type", "application/zstd")
	if resp.StatusCode != http.StatusCreated || b.got != 5000 || b.opts.Name != "db" || b.opts.Pool != "default" {
		t.Fatalf("%d %s %+v", resp.StatusCode, body, b)
	}
	if resp, _ = admin.req("POST", "/api/v1/domains/import-archive?options=%7B%22nope%22:1%7D", "x"); resp.StatusCode != http.StatusBadRequest {
		t.Fatal(resp.StatusCode)
	}
	if resp, body = admin.req("POST", "/api/v1/domains/import-archive", `{"pool":"default","volume":"db.vm.tar.zst","options":{"pool":"default"}}`, "Content-Type", "application/json"); resp.StatusCode != http.StatusAccepted {
		t.Fatal(resp.StatusCode, body)
	}
	if resp, _ = admin.req("POST", "/api/v1/domains/import-archive", `{"options":{}}`, "Content-Type", "application/json"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatal(resp.StatusCode)
	}
	if _, body = admin.req("POST", "/api/v1/archives/check", "the head"); !strings.Contains(body, `"name":"the head"`) {
		t.Fatal(body)
	}
	if _, body = admin.req("POST", "/api/v1/archives/check", `{"pool":"default","volume":"v1"}`, "Content-Type", "application/json"); !strings.Contains(body, `"name":"v1"`) {
		t.Fatal(body)
	}
	if resp, body = admin.req("POST", "/api/v1/domains/u/export", `{"pool":"default"}`); resp.StatusCode != http.StatusAccepted {
		t.Fatal(resp.StatusCode, body)
	}
}
