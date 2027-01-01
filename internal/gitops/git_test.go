package gitops

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repository serves a real one over HTTP; with a password if one is given.
func repository(t *testing.T, password string) (url, work string, git func(...string)) {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, serr := os.Stat(backend); err != nil || serr != nil {
		t.Skip("git http-backend is not installed")
	}
	root := t.TempDir()
	work = filepath.Join(root, "work")
	git = func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, p, _ := r.BasicAuth(); p != password {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/moved/") {
			http.Redirect(w, r, "/work"+strings.TrimPrefix(r.URL.Path, "/moved")+"?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/work/.git", work, git
}

func put(t *testing.T, dir, name, text string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGitReads(t *testing.T) {
	url, work, git := repository(t, "")
	put(t, work, "hosts/a b.yaml", web)
	put(t, work, "hosts/deep/c.yml", "kind: x")
	put(t, work, "hosts/readme.md", "no")
	put(t, work, ".github/workflows/ci.yaml", "on: push")
	if err := os.Symlink("/etc/passwd", filepath.Join(work, "hosts/evil.yaml")); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "First: machines")
	g, r := Git{Dir: t.TempDir()}, Repo{URL: url, Branch: "main"}
	head, err := g.Head(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"", "hosts"} {
		r.Folder = folder
		commit, subject, files, err := g.Read(t.Context(), r)
		if err != nil || commit != head || subject != "First: machines" || len(files) != 2 || string(files["hosts/a b.yaml"]) != web {
			t.Fatalf("%q: %s %s %q %v", folder, commit, subject, files, err)
		}
	}
	if r.Folder = "nothing"; true {
		if _, _, _, err := g.Read(t.Context(), r); err == nil || !strings.Contains(err.Error(), "no folder") {
			t.Fatal(err)
		}
	}
	if _, err := g.Head(t.Context(), Repo{URL: url, Branch: "nothing"}); err == nil {
		t.Fatal("a branch that is not there")
	}
	left, _ := os.ReadDir(g.Dir)
	if len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestGitToken(t *testing.T) {
	url, work, git := repository(t, "s3cret")
	put(t, work, "a.yaml", web)
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	g := Git{Dir: t.TempDir()}
	if _, err := g.Head(t.Context(), Repo{URL: url, Branch: "main", Token: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Head(t.Context(), Repo{URL: url, Branch: "main", Token: "wrong-one"}); err == nil || strings.Contains(err.Error(), "wrong-one") || !strings.Contains(err.Error(), "token") {
		t.Fatal(err)
	}
	moved := strings.Replace(url, "/work/", "/moved/", 1)
	if _, err := g.Head(t.Context(), Repo{URL: moved, Branch: "main", Token: "s3cret"}); err == nil {
		t.Fatal("followed a redirect with the token")
	}
}
