package oci

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseReference(t *testing.T) {
	for in, want := range map[string]string{
		"nginx": "docker.io/library/nginx:latest", "grafana/grafana:12.0": "docker.io/grafana/grafana:12.0", "ghcr.io/a/b": "ghcr.io/a/b:latest",
		"localhost:5000/x": "localhost:5000/x:latest", "docker://redis:7": "docker.io/library/redis:7",
		"a@sha256:" + strings.Repeat("0", 64): "docker.io/library/a@sha256:" + strings.Repeat("0", 64),
	} {
		if r, err := ParseReference(in); err != nil || r.String() != want {
			t.Errorf("%s = %s, %v", in, r, err)
		}
	}
	for _, bad := range []string{"", "UPPER", "a b", "x:", "a@sha256:12", "ghcr.io/../x", "evil.com:99999999/x", "-x", "a/$(id)"} {
		if r, err := ParseReference(bad); err == nil {
			t.Errorf("%q accepted as %s", bad, r)
		}
	}
}

func layerOf(files ...*tar.Header) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, h := range files {
		body := h.Uname // the content, for brevity
		h.Uname = ""
		h.Size = int64(len(body))
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		_ = w.WriteHeader(h)
		_, _ = io.WriteString(w, body)
	}
	_ = w.Close()
	_ = z.Close()
	return b.Bytes()
}

func file(name, body string) *tar.Header {
	return &tar.Header{Name: name, Typeflag: tar.TypeReg, Uname: body}
}

func TestPullAndUnpack(t *testing.T) {
	one := layerOf(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755}, file("etc/old", "old"), file("etc/keep", "keep"), file("opt/a", "a"), file("opt/b", "b"),
		&tar.Header{Name: "bin/su", Typeflag: tar.TypeReg, Uname: "x", Mode: 0o4755, Uid: 0, Gid: 5},
		&tar.Header{Name: "dev/null", Typeflag: tar.TypeChar}, &tar.Header{Name: "bin/su2", Typeflag: tar.TypeLink, Linkname: "bin/su"})
	two := layerOf(file("etc/.wh.old", ""), file("opt/new", "new"), file("opt/.wh..wh..opq", ""), &tar.Header{Name: "home", Typeflag: tar.TypeSymlink, Linkname: "/var/home"})
	config := []byte(fmt.Sprintf(`{"architecture":%q,"os":"linux","config":{"User":"nginx","Env":["A=1"],"Entrypoint":["/run"],"ExposedPorts":{"80/tcp":{}}}}`, runtime.GOARCH))
	blobs := map[string][]byte{digestOf(one): one, digestOf(two): two, digestOf(config): config}
	man := []byte(fmt.Sprintf(`{"config":{"digest":%q},"layers":[{"digest":%q,"size":%d,"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip"},{"digest":%q,"size":%d}]}`, digestOf(config), digestOf(one), len(one), digestOf(two), len(two)))
	index := []byte(fmt.Sprintf(`{"manifests":[{"digest":"sha256:%s","platform":{"os":"windows","architecture":%q}},{"digest":%q,"platform":{"os":"linux","architecture":%q}}]}`, strings.Repeat("0", 64), runtime.GOARCH, digestOf(man), runtime.GOARCH))
	gets := map[string]int{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if u, p, _ := r.BasicAuth(); u != "me" || p != "pw" {
				t.Errorf("signed in as %q", u)
			}
			_, _ = io.WriteString(w, `{"token":"tok"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="x",scope="repository:app/web:pull"`)
			w.WriteHeader(401)
			return
		}
		gets[r.URL.Path]++
		switch p := strings.TrimPrefix(r.URL.Path, "/v2/app/web/"); {
		case p == "manifests/1.0":
			_, _ = w.Write(index)
		case p == "manifests/"+digestOf(man):
			_, _ = w.Write(man)
		case strings.HasPrefix(p, "blobs/"):
			_, _ = w.Write(blobs[p[6:]])
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Cache: t.TempDir(), Auth: func(string) (string, string) { return "me", "pw" }}
	ref, err := ParseReference(strings.TrimPrefix(srv.URL, "http://") + "/app/web:1.0")
	if err != nil {
		t.Fatal(err)
	}
	quiet := func(string) {}
	img, err := c.Pull(t.Context(), ref, runtime.GOARCH, quiet)
	if err != nil || img.Digest != digestOf(man) || img.Config.User != "nginx" || len(img.Layers) != 2 {
		t.Fatalf("%+v %v", img, err)
	}
	if _, err := c.Pull(t.Context(), ref, "riscv64", quiet); err == nil || !strings.Contains(err.Error(), "riscv64") {
		t.Errorf("another architecture: %v", err)
	}
	if _, err := c.Pull(t.Context(), ref, runtime.GOARCH, quiet); err != nil || gets["/v2/app/web/blobs/"+digestOf(one)] != 1 {
		t.Errorf("a layer was downloaded twice: %v %v", gets, err)
	}
	if os.Geteuid() != 0 {
		t.Skip("unpacking needs root")
	}
	dir := t.TempDir()
	if err := img.Unpack(t.Context(), dir, 100000); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"etc/old": false, "etc/keep": true, "opt/a": false, "opt/b": false, "opt/new": true, "dev/null": false, "bin/su2": true, "etc/.wh.old": false} {
		if _, err := os.Lstat(filepath.Join(dir, p)); (err == nil) != want {
			t.Errorf("%s there: %v", p, err == nil)
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "bin/su"))
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); st.Uid != 100000 || st.Gid != 100005 || fi.Mode()&os.ModeSetuid == 0 {
		t.Errorf("owner %d:%d mode %v", st.Uid, st.Gid, fi.Mode())
	}
	blobs[digestOf(two)] = append(two[:len(two)-1:len(two)-1], 0xff)
	c.Cache = t.TempDir()
	if _, err := c.Pull(t.Context(), ref, runtime.GOARCH, quiet); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a layer with another digest: %v", err)
	}
}

// An image must not write outside the container's folder.
func TestUnpackStaysInside(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	top := t.TempDir()
	if err := os.WriteFile(filepath.Join(top, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, files := range map[string][]*tar.Header{
		"dots":         {file("../../secret", "evil")},
		"through link": {&tar.Header{Name: "out", Typeflag: tar.TypeSymlink, Linkname: ".."}, file("out/secret", "evil")},
		"hard link":    {&tar.Header{Name: "l", Typeflag: tar.TypeLink, Linkname: "../secret"}, file("l", "evil")},
		"whiteout":     {&tar.Header{Name: "out", Typeflag: tar.TypeSymlink, Linkname: ".."}, file("out/.wh.secret", "")},
		"dir mode":     {&tar.Header{Name: "out", Typeflag: tar.TypeSymlink, Linkname: "../secret"}, &tar.Header{Name: "out/", Typeflag: tar.TypeDir, Mode: 0o777}},
	} {
		dir := filepath.Join(top, "root")
		_ = os.RemoveAll(dir)
		_ = os.Mkdir(dir, 0o755)
		p := filepath.Join(top, "layer")
		_ = os.WriteFile(p, layerOf(files...), 0o600)
		_ = Image{Layers: []string{p}, kinds: []string{""}}.Unpack(t.Context(), dir, 0)
		b, err := os.ReadFile(filepath.Join(top, "secret"))
		if fi, _ := os.Stat(filepath.Join(top, "secret")); err != nil || string(b) != "s" || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s reached a file outside: %q %v", name, b, err)
		}
	}
}

func TestPrune(t *testing.T) {
	c := &Client{Cache: t.TempDir()}
	for _, n := range []string{"layer-old", "layer-new", "other"} {
		_ = os.WriteFile(filepath.Join(c.Cache, n), nil, 0o600)
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(filepath.Join(c.Cache, "layer-old"), old, old)
	_ = os.Chtimes(filepath.Join(c.Cache, "other"), old, old)
	c.Prune(24 * time.Hour)
	if l, _ := os.ReadDir(c.Cache); len(l) != 2 {
		t.Errorf("%v", l)
	}
}

// VIRTOMIR_LIVE_OCI=nginx:alpine go test -run Live ./internal/oci pulls from the real registry.
func TestLive(t *testing.T) {
	name := os.Getenv("VIRTOMIR_LIVE_OCI")
	if name == "" {
		t.Skip("VIRTOMIR_LIVE_OCI names no image")
	}
	r, err := ParseReference(name)
	if err != nil {
		t.Fatal(err)
	}
	img, err := (&Client{Cache: t.TempDir()}).Pull(t.Context(), r, runtime.GOARCH, func(s string) { t.Log(s) })
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := img.Unpack(t.Context(), dir, 100000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "etc")); err != nil {
		t.Error(err)
	}
	t.Logf("%+v", img.Config)
}
