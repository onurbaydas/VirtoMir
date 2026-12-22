package remotes

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreKeepsTheToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remotes.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Complete(Remote{Name: " lab ", URL: "lab.example/", Token: "vmt_secret"})
	if err != nil || r.URL != "https://lab.example:8420" || r.Name != "lab" {
		t.Fatalf("%+v %v", r, err)
	}
	if err := s.Put(r); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if s, err = Open(path); err != nil || s.List()[0].Token != Secret {
		t.Fatalf("%+v %v", s.List(), err)
	}
	if r, err = s.Complete(Remote{Name: "lab", URL: "https://lab.example:8420", Token: Secret}); err != nil || r.Token != "vmt_secret" {
		t.Errorf("%+v %v", r, err)
	}
	for _, bad := range []Remote{
		{Name: "lab", URL: "https://evil.example", Token: Secret}, // the token would go elsewhere
		{Name: "x", URL: "http://lab.example", Token: "t"},
		{Name: "x", URL: "https://a:b@lab.example", Token: "t"},
		{Name: "x", URL: "https://lab.example/path", Token: "t"},
		{Name: "../x", URL: "https://lab.example", Token: "t"},
		{Name: "x", URL: "https://lab.example"},
	} {
		if _, err := s.Complete(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if ok, err := s.Delete("lab"); !ok || err != nil {
		t.Error(ok, err)
	}
	if ok, _ := s.Delete("lab"); ok {
		t.Error("deleted twice")
	}
}

func TestDo(t *testing.T) {
	seen := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen++
		switch {
		case r.Header.Get("Authorization") != "Bearer good":
			w.WriteHeader(401)
		case r.URL.Path == "/away":
			http.Redirect(w, r, "https://evil.example/", http.StatusFound)
		case r.URL.Path == "/no":
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"error":"the pool is full"}`))
		default:
			_, _ = w.Write([]byte(`{"version":"1"}`))
		}
	}))
	defer srv.Close()
	r := Remote{Name: "lab", URL: srv.URL, Token: "good"}
	var u *Untrusted
	if err := r.Do(t.Context(), "GET", "/", "", nil, nil); !errors.As(err, &u) || seen != 0 {
		t.Fatalf("%v, and the token was sent %d times", err, seen)
	}
	r.Fingerprint = strings.ToUpper(u.Fingerprint)
	var out struct{ Version string }
	if err := r.Do(t.Context(), "GET", "/", "", nil, &out); err != nil || out.Version != "1" {
		t.Error(out, err)
	}
	if err := r.Do(t.Context(), "GET", "/no", "", nil, &out); err == nil || err.Error() != "lab: the pool is full" {
		t.Error(err)
	}
	if err := r.Do(t.Context(), "GET", "/away", "", nil, nil); err == nil {
		t.Error("followed to another address")
	}
	r.Token = "old"
	if err := r.Do(t.Context(), "GET", "/", "", nil, nil); err == nil || !strings.Contains(err.Error(), "does not accept the API token") {
		t.Error(err)
	}
	r.Fingerprint = strings.Repeat("00", 32)
	if err := r.Do(t.Context(), "GET", "/", "", nil, nil); !errors.As(err, &u) {
		t.Errorf("another certificate than the pinned one: %v", err)
	}
}
