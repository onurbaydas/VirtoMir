package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/s3"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

func testStore(t *testing.T, e Endpoint) *Store {
	t.Helper()
	dir := t.TempDir()
	es, err := sharedstore.Open[Endpoint]("object storage", filepath.Join(dir, "s3.json"))
	if err != nil {
		t.Fatal(err)
	}
	bs, err := sharedstore.Open[Bucket]("bucket", filepath.Join(dir, "buckets.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{Endpoints: es, Buckets: bs}
	if err := s.Endpoints.Create(e); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRGW(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	refuseQuota := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := "admin"
		if strings.Contains(r.Header.Get("Authorization"), "Credential=OWN/") {
			who = "owner"
		}
		mu.Lock()
		calls = append(calls, who+" "+r.Method+" "+r.URL.Path+" "+r.URL.Query().Get("uid")+" "+r.URL.Query().Get("max-size-kb"))
		mu.Unlock()
		switch {
		case r.URL.Query().Has("quota") && refuseQuota:
			w.WriteHeader(500)
		case r.URL.Path == "/admin/user" && r.Method == http.MethodPut && !r.URL.Query().Has("quota"):
			_, _ = io.WriteString(w, `{"user_id":"x","keys":[{"access_key":"OWN","secret_key":"ownsecret"}]}`)
		case r.URL.Path == "/":
			_, _ = io.WriteString(w, `<ListAllMyBucketsResult><Buckets/></ListAllMyBucketsResult>`)
		}
	}))
	defer srv.Close()
	e := Endpoint{Kind: RGW, URL: srv.URL, AccessKey: "ADM", SecretKey: "s"}
	if err := e.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := testStore(t, e)
	calls = nil
	b, err := s.Create(t.Context(), Bucket{Name: "photos", Project: "web", QuotaGiB: 5})
	if err != nil || b.AccessKey != "OWN" || b.User != "virtomir-photos" {
		t.Fatalf("%+v %v", b, err)
	}
	want := []string{"admin PUT /admin/user virtomir-photos ", "owner PUT /photos  ", "admin PUT /admin/user virtomir-photos 5242880"}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls %q", calls)
	}
	// What fails half way leaves nothing behind.
	refuseQuota, calls = true, nil
	if _, err := s.Create(t.Context(), Bucket{Name: "music", Project: "web", QuotaGiB: 5}); err == nil {
		t.Error("no error")
	}
	if all := strings.Join(calls, "\n"); !strings.Contains(all, "owner DELETE /music") || !strings.HasSuffix(all, "admin DELETE /admin/user virtomir-music ") {
		t.Errorf("left behind: %q", calls)
	}
	if _, ok := s.Buckets.Get("music"); ok {
		t.Error("a bucket that was not made is listed")
	}
	calls = nil
	if err := s.Delete(t.Context(), "photos"); err != nil || calls[0] != "owner DELETE /photos  " || len(s.Buckets.List()) != 0 {
		t.Errorf("%v %q", err, calls)
	}
}

func TestRefusals(t *testing.T) {
	s := testStore(t, Endpoint{Kind: Plain, URL: "http://127.0.0.1:1", AccessKey: "a", SecretKey: "b"})
	for name, b := range map[string]Bucket{
		"name": {Name: "Up_Case", Project: "p"}, "no project": {Name: "good-name"}, "limit": {Name: "good-name", Project: "p", QuotaGiB: 1},
	} {
		if _, err := s.Create(t.Context(), b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, u := range []string{"s3.example.com", "file:///etc", "https://user:pw@s3.example.com"} {
		if err := (Endpoint{Kind: Plain, URL: u, AccessKey: "a", SecretKey: "b"}).Check(t.Context()); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", u, err)
		}
	}
}

// TestRealMinIO runs a real server: VIRTOMIR_MINIO=/path/to/minio go test ./internal/objstore
func TestRealMinIO(t *testing.T) {
	bin := os.Getenv("VIRTOMIR_MINIO")
	if bin == "" {
		t.Skip("VIRTOMIR_MINIO names no minio program")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := l.Addr().String()
	l.Close()
	cmd := exec.Command(bin, "server", "--quiet", "--address", at, t.TempDir())
	cmd.Env = append(os.Environ(), "MINIO_ROOT_USER=admin", "MINIO_ROOT_PASSWORD=secret123", "MINIO_CI_CD=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	e := Endpoint{Kind: MinIO, URL: "http://" + at, AccessKey: "admin", SecretKey: "secret123"}
	for i := 0; ; i++ {
		if err = e.Check(t.Context()); err == nil {
			break
		}
		if i > 100 {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := (Endpoint{Kind: MinIO, URL: e.URL, AccessKey: "admin", SecretKey: "wrong"}).Check(t.Context()); err == nil {
		t.Error("a wrong key was taken")
	}
	s := testStore(t, e)
	ctx := context.Background()
	b, err := s.Create(ctx, Bucket{Name: "photos", Project: "web", QuotaGiB: 1, Locked: false})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Create(ctx, Bucket{Name: "locked", Project: "db", Locked: true})
	if err != nil {
		t.Fatal(err)
	}
	mine := &s3.Client{Endpoint: e.URL, AccessKey: b.AccessKey, SecretKey: b.SecretKey}
	data := bytes.Repeat([]byte("x"), 3000)
	if err := mine.PutSmall(ctx, "photos", "a/b c+d.txt", data); err != nil {
		t.Fatal(err)
	}
	r, _, err := mine.Get(ctx, "photos", "a/b c+d.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if !bytes.Equal(got, data) {
		t.Error("the object differs")
	}
	if err := mine.PutSmall(ctx, "locked", "x", data); err == nil {
		t.Error("the key reaches another project's bucket")
	}
	if err := mine.DeleteBucket(ctx, "photos"); err == nil {
		t.Error("the key can delete the bucket under VirtoMir")
	}
	if n, c, more, err := s.Usage(ctx, b, 100); err != nil || n != 3000 || c != 1 || more {
		t.Errorf("usage %d %d %v %v", n, c, more, err)
	}
	if _, err := s.SetQuota(ctx, "photos", 2); err != nil {
		t.Error(err)
	}
	if on, err := (&s3.Client{Endpoint: e.URL, AccessKey: other.AccessKey, SecretKey: other.SecretKey}).LockEnabled(ctx, "locked"); err != nil || !on {
		t.Errorf("object lock: %v %v", on, err)
	}
	// Large objects go up in parts; a locked one stays.
	big := bytes.Repeat([]byte("0123456789abcdef"), (s3.PartSize+1<<20)/16)
	if err := mine.Put(ctx, "photos", "big", bytes.NewReader(big), int64(len(big)), func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if r, n, err := mine.Get(ctx, "photos", "big"); err != nil || n != int64(len(big)) {
		t.Errorf("%d %v", n, err)
	} else {
		got, _ := io.ReadAll(r)
		r.Close()
		if !bytes.Equal(got, big) {
			t.Error("the parts were put together wrongly")
		}
	}
	admin := e.client()
	if err := admin.PutSmall(ctx, "locked", "keep", data); err != nil {
		t.Fatal(err)
	}
	if n, err := admin.Lock(ctx, "locked", "", time.Now().Add(time.Hour), false, nil); err != nil || n != 1 {
		t.Errorf("lock: %d %v", n, err)
	}
	if err := s.Delete(ctx, "photos"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bucket with objects: %v", err)
	}
	for _, k := range []string{"a/b c+d.txt", "big"} {
		if err := mine.Delete(ctx, "photos", k); err != nil {
			t.Error(err)
		}
	}
	if err := s.Delete(ctx, "photos"); err != nil {
		t.Error(err)
	}
	if _, err := mine.Buckets(ctx); err == nil {
		t.Error("the bucket's key still works")
	}
}
