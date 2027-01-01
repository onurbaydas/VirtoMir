package api

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestReachedAt: a join code names an address other hosts can use.
func TestReachedAt(t *testing.T) {
	s := &Server{listenAll: true, listenPort: "8420"}
	if got := s.reachedAt("kvm1:8420"); got != "kvm1:8420" {
		t.Errorf("a name was changed to %s", got)
	}
	for _, in := range []string{"127.0.0.1:9000", "localhost:8420", "[::1]:8420", "localhost"} {
		got := s.reachedAt(in)
		if got == in {
			continue // a machine without any network has nothing better
		}
		host, port, err := net.SplitHostPort(got)
		if err != nil || port != "8420" || net.ParseIP(host).IsLoopback() {
			t.Errorf("%s became %s", in, got)
		}
	}
}

// TestOnlyLocal: a host nobody else reaches says so instead of handing out a code that cannot work.
func TestOnlyLocal(t *testing.T) {
	s := &Server{listenLocal: true}
	w := httptest.NewRecorder()
	if !s.onlyLocal(w) || w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "0.0.0.0:8420") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if (&Server{}).onlyLocal(httptest.NewRecorder()) {
		t.Error("refused without reason")
	}
}

// TestInstallScriptParses: the script for other hosts is valid, and opens them only as far as a
// cluster needs.
func TestInstallScriptParses(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(installScript)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_, rest, _ := strings.Cut(installScript, "listen() {")
	body, _, _ := strings.Cut(rest, "\n}\n")
	conf := filepath.Join(t.TempDir(), "virtomird")
	run := func() string {
		if out, err := exec.Command("sh", "-euc", "listen() {"+body+"\n}\nlisten \"$1\"", "sh", conf).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		b, _ := os.ReadFile(conf)
		return string(b)
	}
	if got := run(); !strings.Contains(got, `VIRTOMIRD_ARGS="-listen 0.0.0.0:8420"`) {
		t.Errorf("new host: %s", got)
	}
	for in, want := range map[string]string{
		"VIRTOMIRD_ARGS=\"-listen 127.0.0.1:8420 -root-login=false\"\n": "VIRTOMIRD_ARGS=\"-listen 0.0.0.0:8420 -root-login=false\"\n",
		"VIRTOMIRD_ARGS=\"-listen 10.0.0.5:8420\"\n":                    "VIRTOMIRD_ARGS=\"-listen 10.0.0.5:8420\"\n",
	} {
		if err := os.WriteFile(conf, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := run(); got != want {
			t.Errorf("%q became %q", in, got)
		}
	}
}
