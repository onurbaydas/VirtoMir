package admin

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// onlyRuns is a host like a guest agent: programs to their end, nothing else.
type onlyRuns struct{ l Local }

func (o onlyRuns) Do(ctx context.Context, c Cmd) (Result, error) { return o.l.Do(ctx, c) }
func (onlyRuns) Carrier() []string                               { return []string{"qemu-guest-agent.service"} }

// TestEngineThroughPrograms speaks the engine's API over a program's input and output, the
// way a guest agent has to.
func TestEngineThroughPrograms(t *testing.T) {
	if _, err := exec.LookPath("socat"); err != nil {
		t.Skip("socat stands in for docker system dial-stdio")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	body := ""
	mux := http.NewServeMux()
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"Version":"29.1"}`)) })
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Err() != nil {
			t.Error("the engine thinks the caller has left")
		}
		_, _ = w.Write([]byte(`[{"Id":"abc","Names":["/web"],"Image":"nginx","State":"running","Status":"Up"}]`))
	})
	mux.HandleFunc("POST /volumes/create", func(_ http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		body = b.String()
	})
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: mux}}
	srv.Start()
	defer srv.Close()
	fake := "#!/bin/sh\n[ \"$1\" = --host ] && [ \"$3 $4\" = 'system dial-stdio' ] || exit 9\nexec socat - \"UNIX-CONNECT:${2#unix://}\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dockerd"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for name, h := range map[string]Host{"agent": onlyRuns{}, "streams": struct {
		onlyRuns
		Streamer
	}{onlyRuns{}, Local{}}} {
		m := Engines(h)
		m.DockerSocket, m.PodmanSocket, m.ContainerdSocket = sock, sock+".podman", sock+".none"
		e, err := m.Engine(engines.Docker)
		if err != nil {
			t.Fatal(err)
		}
		if i := e.Info(t.Context()); i.State != "running" || i.Version != "29.1" {
			t.Fatalf("%s: %+v", name, i)
		}
		cs, err := e.Containers(t.Context())
		if err != nil || len(cs) != 1 || cs[0].Name != "web" {
			t.Fatalf("%s: %+v %v", name, cs, err)
		}
		if err := e.CreateVolume(t.Context(), "data"); err != nil || !strings.Contains(body, "data") {
			t.Fatalf("%s: %v %q", name, err, body)
		}
	}
	if _, err := Engines(onlyRuns{}).Term(t.Context(), nil); err != ErrNoTerminal {
		t.Errorf("a terminal through an agent: %v", err)
	}
}
