package images

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/signature"
)

var h256, h512 = strings.Repeat("ab", 32), strings.Repeat("cd", 64)

func TestBuiltinCatalog(t *testing.T) {
	l, err := parse(builtin)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, i := range l {
		if seen[i.ID] {
			t.Errorf("%s is listed twice", i.ID)
		}
		seen[i.ID] = true
		for arch, s := range i.Sources {
			if !strings.HasPrefix(s.Dir, "https://") {
				t.Errorf("%s %s is not https: %s", i.ID, arch, s.Dir)
			}
		}
	}
	for _, id := range []string{"debian-13", "ubuntu-24.04", "fedora-45", "alpine-3.24"} {
		if !seen[id] {
			t.Errorf("%s is missing", id)
		}
	}
}

func resolve(t *testing.T, files map[string]string, s Source) (Build, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/d/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	s.Dir = srv.URL + "/d/"
	b, err := Image{ID: "x", Name: "X", Sources: map[string]Source{runtime.GOARCH: s}}.Resolve(context.Background())
	b.URL = strings.TrimPrefix(b.URL, s.Dir)
	return b, err
}

func TestResolve(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		src   Source
		want  Build
		err   string
	}{
		"GNU, SHA-512": {map[string]string{"SHA512SUMS": h256 + "  other.raw\n" + h512 + "  d.qcow2\n"},
			Source{Sums: "SHA512SUMS", File: "d.qcow2"}, Build{URL: "d.qcow2", Sum: h512}, ""},
		"binary marker": {map[string]string{"S": strings.ToUpper(h256) + " *d.img\n"},
			Source{Sums: "S", File: "d.img"}, Build{URL: "d.img", Sum: h256}, ""},
		"Fedora: found in the listing, BSD lines in a clear-signed file": {map[string]string{
			"":                   "<a href=\"../\">up</a><a href=\"F-43-1.6-CHECKSUM\">x</a><a href=\"F-43-1.12-CHECKSUM\">x</a>",
			"F-43-1.12-CHECKSUM": "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n# F-43-1.12.qcow2: 5 bytes\nSHA256 (F-43-1.12.qcow2) = " + h256 + "\n-----BEGIN PGP SIGNATURE-----\n",
		}, Source{Sums: "^F-43-.*-CHECKSUM$", File: `^F-43-.*\.qcow2$`}, Build{URL: "F-43-1.12.qcow2", Sum: h256}, ""},
		"Alpine: a checksum alone, r10 after r9": {map[string]string{
			"": `<a href="a-r9.qcow2.sha512">a</a><a href="a-r10.qcow2.sha512">b</a>`, "a-r10.qcow2.sha512": h512 + "\n",
		}, Source{Sums: `^a-r[0-9]+\.qcow2\.sha512$`}, Build{URL: "a-r10.qcow2", Sum: h512}, ""},
		"not listed":         {map[string]string{"S": h256 + "  other\n"}, Source{Sums: "S", File: "d"}, Build{}, "no checksum"},
		"weak checksum":      {map[string]string{"S": strings.Repeat("a", 32) + "  d\n"}, Source{Sums: "S", File: "d"}, Build{}, "no checksum"},
		"checksums are gone": {nil, Source{Sums: "S", File: "d"}, Build{}, "404"},
		"wrong signature": {map[string]string{"S": h256 + "  d\n", "S.gpg": "nonsense"},
			Source{Sums: "S", File: "d", Signature: "S.gpg", Key: "ubuntu"}, Build{}, "not signed by its publisher"},
	} {
		b, err := resolve(t, c.files, c.src)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil || b != c.want {
			t.Errorf("%s: %+v %v", name, b, err)
		}
	}
}

func TestSignedChecksums(t *testing.T) {
	sums, _ := os.ReadFile("testdata/ubuntu-SHA256SUMS")
	sig, _ := os.ReadFile("testdata/ubuntu-SHA256SUMS.gpg")
	src := Source{Sums: "S", File: "ubuntu-24.04-server-cloudimg-amd64.img", Signature: "S.gpg", Key: "ubuntu"}
	b, err := resolve(t, map[string]string{"S": string(sums), "S.gpg": string(sig)}, src)
	if err != nil || !b.Signed || len(b.Sum) != 64 {
		t.Fatalf("%+v %v", b, err)
	}
	_, err = resolve(t, map[string]string{"S": string(sums) + "\n", "S.gpg": string(sig)}, src)
	if !errors.Is(err, signature.ErrBadSignature) {
		t.Fatalf("changed checksums: %v", err)
	}
}

func TestExtraCatalog(t *testing.T) {
	f := filepath.Join(t.TempDir(), "own.json")
	write := func(s string) {
		if err := os.WriteFile(f, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := Catalog{Extra: f}
	write(`[{"id":"debian-13","name":"Our Debian","sources":{"` + runtime.GOARCH + `":{"dir":"http://mirror/d/","sums":"S","file":"d"}}},
		{"id":"ours","name":"Ours","sources":{"` + runtime.GOARCH + `":{"dir":"http://mirror/o/","sums":"S","file":"o"}}}]`)
	l, err := c.List(context.Background())
	if err != nil || l[0].Name != "Our Debian" || l[1].ID != "ours" || l[2].ID == "debian-13" {
		t.Fatalf("%v %v", l, err)
	}
	// A broken list is reported; the built-in images still work.
	write(`[{"id":"x","name":"X","sources":{"amd64":{"dir":"http://mirror/d/","file":"d"}}}]`)
	if _, err := c.List(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("no checksum: %v", err)
	}
	if _, err := c.Get(context.Background(), "debian-13"); err != nil {
		t.Fatal(err)
	}
	if _, err := (Catalog{}).Get(context.Background(), "nope"); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
}

func TestVolumeNames(t *testing.T) {
	v := Build{Sum: h256}.Volume("debian-13")
	if v != "debian-13.abababababab.qcow2" || !IsVolume("debian-13", v) || IsVolume("debian-1", v) || IsVolume("debian-13", "debian-13.qcow2") {
		t.Fatal(v)
	}
}

// TestLive asks every distribution in the catalogue: VIRTOMIR_LIVE_IMAGES=1 go test -run Live.
func TestLive(t *testing.T) {
	if os.Getenv("VIRTOMIR_LIVE_IMAGES") == "" {
		t.Skip("needs the internet")
	}
	l, _ := parse(builtin)
	for _, i := range l {
		b, err := i.Resolve(context.Background())
		if err == nil {
			resp, e := http.Head(b.URL)
			if err = e; e == nil && resp.StatusCode != http.StatusOK {
				err = errors.New(b.URL + " " + resp.Status)
			}
		}
		if err != nil {
			t.Errorf("%s: %v", i.ID, err)
			continue
		}
		t.Log(i.ID, b.URL, b.Sum[:12], b.Signed)
	}
}
