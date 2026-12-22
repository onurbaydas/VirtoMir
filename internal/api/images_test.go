package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/images"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// dirBackend keeps volumes as files, like a directory pool.
type dirBackend struct {
	poolBackend
	dir string
}

func (d *dirBackend) ListVolumes(string) ([]virt.Volume, error) {
	es, err := os.ReadDir(d.dir)
	var out []virt.Volume
	for _, e := range es {
		out = append(out, virt.Volume{Name: e.Name(), Path: filepath.Join(d.dir, e.Name())})
	}
	return out, err
}

func (d *dirBackend) UploadVolume(_ context.Context, _, name string, _ int64, r io.Reader) (virt.Volume, error) {
	f, err := os.Create(filepath.Join(d.dir, name))
	if err != nil {
		return virt.Volume{}, err
	}
	defer f.Close()
	_, err = io.Copy(f, r)
	return virt.Volume{Name: name, Path: f.Name()}, err
}

func (d *dirBackend) DeleteVolume(_, name string) error { return os.Remove(filepath.Join(d.dir, name)) }

func (d *dirBackend) names() []string {
	vols, _ := d.ListVolumes("")
	out := []string{}
	for _, v := range vols {
		out = append(out, v.Name)
	}
	return out
}

func TestCatalogImages(t *testing.T) {
	body, listed := "image one", "image one"
	down, downloads := false, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down:
			http.Error(w, "gone", http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/SUMS"):
			sum := sha256.Sum256([]byte(listed))
			fmt.Fprintf(w, "%s  os.qcow2\n", hex.EncodeToString(sum[:]))
		default:
			downloads++
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			_, _ = io.WriteString(w, body)
		}
	}))
	defer srv.Close()
	own := filepath.Join(t.TempDir(), "own.json")
	entry, _ := json.Marshal([]images.Image{{ID: "ours", Name: "Our OS", Sources: map[string]images.Source{
		runtime.GOARCH: {Dir: srv.URL + "/", Sums: "SUMS", File: "os.qcow2"}}}})
	_ = os.WriteFile(own, entry, 0o600)

	b := &dirBackend{dir: t.TempDir()}
	b.pools = []virt.Pool{{Name: "default", Active: true, Type: "dir", Path: b.dir}}
	s, h := enterpriseServer(t, b)
	s.images = images.Catalog{Extra: own}

	create := func() (*httptest.ResponseRecorder, string) {
		rec := do(h, "POST", "/api/v1/domains?wait=true", `{"name":"web","vcpus":1,"memoryMiB":1024,"pool":"default","diskGiB":10,"baseImage":"catalog:ours"}`, nil)
		if len(b.created) == 0 {
			return rec, ""
		}
		return rec, b.created[len(b.created)-1].BaseImage
	}
	rec, first := create()
	if rec.Code != http.StatusCreated || !strings.HasPrefix(filepath.Base(first), "ours.") {
		t.Fatalf("%d %s %s", rec.Code, rec.Body, first)
	}
	if raw, _ := os.ReadFile(first); string(raw) != body {
		t.Fatalf("image holds %q", raw)
	}
	if rec = do(h, "GET", "/api/v1/images", "", nil); !strings.Contains(rec.Body.String(), `{"id":"ours","name":"Our OS","pools":["default"]}`) {
		t.Fatal(rec.Body)
	}
	// The next machine uses the kept file, unless it was damaged.
	if _, again := create(); again != first || downloads != 1 {
		t.Fatalf("second machine: %s, %d downloads", again, downloads)
	}
	_ = os.WriteFile(first, []byte("half"), 0o600)
	if _, again := create(); again != first || downloads != 2 {
		t.Fatalf("damaged file: %s, %d downloads", again, downloads)
	}
	// Without the publisher the kept build is good enough.
	down = true
	if rec, again := create(); again != first || rec.Code != http.StatusCreated {
		t.Fatalf("offline: %d %s", rec.Code, again)
	}
	down = false
	// A newer build replaces the older one; other files stay.
	_ = os.WriteFile(filepath.Join(b.dir, "ours.qcow2"), nil, 0o600)
	body, listed = "image two", "image two"
	if _, second := create(); second == first || !slices.Equal(b.names(), []string{filepath.Base(second), "ours.qcow2"}) {
		t.Fatalf("newer build: %s, pool has %v", second, b.names())
	}
	// A wrong checksum is refused and nothing of it stays.
	made := len(b.created)
	body, listed = "tampered", "image three"
	if rec, _ = create(); rec.Code < 400 || !strings.Contains(rec.Body.String(), "checksum mismatch") || len(b.created) != made || len(b.names()) != 2 {
		t.Fatalf("wrong checksum: %d %s, pool has %v", rec.Code, rec.Body, b.names())
	}
	if rec = do(h, "POST", "/api/v1/domains", `{"name":"web","vcpus":1,"memoryMiB":1024,"baseImage":"catalog:nope"}`, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown image: %d %s", rec.Code, rec.Body)
	}
	// It can be fetched ahead of time too.
	body = listed
	rec = do(h, "POST", "/api/v1/storage/pools/default/download", `{"url":"catalog:ours"}`, nil)
	var j jobs.Job
	_ = json.Unmarshal(rec.Body.Bytes(), &j)
	for j.State == jobs.Running {
		time.Sleep(5 * time.Millisecond)
		j, _ = s.jobs.Get(j.ID)
	}
	if j.State != jobs.Succeeded || !strings.HasPrefix(j.Result, "ours.") {
		t.Fatalf("%+v", j)
	}
}
