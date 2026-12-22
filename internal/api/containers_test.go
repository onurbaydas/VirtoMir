package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// engineServer is a VirtoMir whose host runs one engine, faked on a UNIX socket.
func engineServer(t *testing.T, engine http.Handler) (http.Handler, *activity.Log) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: engine}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	m := auth.New(stubAuthn{}, func(u string) auth.Role {
		return map[string]auth.Role{"onur": auth.Admin, "op": auth.Operator, "view": auth.Viewer}[u]
	})
	log, _ := activity.Open("")
	s := NewServer(Options{Backend: &fakeBackend{host: virt.HostInfo{CPUs: 4, MemoryKiB: 8 << 20}}, Live: &fakeLive{}, Auth: m, Activity: log,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Engines: &engines.Manager{DockerSocket: sock, PodmanSocket: sock + ".none", ContainerdSocket: sock + ".none", Run: engines.Exec{},
			Look: func(string) (string, error) { return "", errors.New("not installed") }}})
	return s.Handler(), log
}

type engineLog struct {
	mu    sync.Mutex
	calls []string
}

func (e *engineLog) add(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, r.Method+" "+r.URL.RequestURI()+" "+string(body))
}

func (e *engineLog) has(s string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Contains(strings.Join(e.calls, "\n"), s)
}

func dockerMux(startFails bool) (*http.ServeMux, *engineLog) {
	log := &engineLog{}
	mux := http.NewServeMux()
	answer := func(pattern string, status int, body string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			log.add(r)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		})
	}
	answer("GET /version", 200, `{"Version":"29.1"}`)
	answer("GET /containers/json", 200, `[{"Id":"abc","Names":["/web"],"Image":"nginx","State":"running","Status":"Up"}]`)
	answer("GET /containers/abc/json", 200, `{"Id":"abc","Name":"/web","Config":{"Env":["PASSWORD=secret"]},"State":{"Status":"running"}}`)
	answer("GET /containers/osd/json", 200, `{"Id":"osd","Name":"/ceph-1","Config":{"Labels":{"ceph":"True"}},"State":{"Status":"running"}}`)
	answer("GET /containers/abc/logs", 200, "\x01\x00\x00\x00\x00\x00\x00\x03hi\n")
	answer("GET /images/json", 200, `[]`)
	answer("POST /images/create", 200, `{"status":"Pull complete"}`)
	answer("POST /containers/create", 201, `{"Id":"new"}`)
	if startFails {
		answer("POST /containers/new/start", 500, `{"message":"port is already allocated"}`)
	} else {
		answer("POST /containers/new/start", 204, "")
	}
	answer("DELETE /containers/new", 204, "")
	answer("POST /containers/abc/stop", 204, "")
	return mux, log
}

func TestContainersByRole(t *testing.T) {
	mux, calls := dockerMux(false)
	h, _ := engineServer(t, mux)
	admin, op, view := signIn(t, h, "onur"), signIn(t, h, "op"), signIn(t, h, "view")

	rec := do(h, "GET", "/api/v1/containers", "", view)
	var list struct {
		Containers []engines.Container
		Errors     map[string]string
	}
	if json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Containers) != 1 || list.Containers[0].Name != "web" || list.Errors == nil {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "GET", "/api/v1/containers/docker/abc", "", view); rec.Code != 200 || strings.Contains(rec.Body.String(), "secret") || !strings.Contains(rec.Body.String(), "PASSWORD=") {
		t.Errorf("a viewer reads: %s", rec.Body)
	}
	if rec = do(h, "GET", "/api/v1/containers/docker/abc", "", admin); !strings.Contains(rec.Body.String(), "PASSWORD=secret") {
		t.Errorf("an admin reads: %s", rec.Body)
	}
	if rec = do(h, "GET", "/api/v1/containers/docker/abc/logs", "", view); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer's logs: %d", rec.Code)
	}
	if rec = do(h, "GET", "/api/v1/containers/docker/abc/logs?tail=5", "", op); rec.Code != 200 || rec.Body.String() != "hi\n" || !calls.has("tail=5") {
		t.Errorf("logs: %d %q", rec.Code, rec.Body)
	}
	if rec = do(h, "POST", "/api/v1/containers/docker/abc/actions/stop", "", op); rec.Code != http.StatusNoContent {
		t.Errorf("stop: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "POST", "/api/v1/containers/docker/osd/actions/stop", "", admin); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Ceph") {
		t.Errorf("stopping an OSD: %d %s", rec.Code, rec.Body)
	}
	if rec = do(h, "DELETE", "/api/v1/containers/docker/osd?force=true", "", admin); rec.Code != http.StatusConflict {
		t.Errorf("removing an OSD: %d", rec.Code)
	}
	if rec = do(h, "GET", "/api/v1/containers/rkt/abc", "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown engine: %d", rec.Code)
	}
}

func waitJob(t *testing.T, h http.Handler, c *http.Cookie, body string) string {
	t.Helper()
	var job struct{ ID, State, Error string }
	if err := json.Unmarshal([]byte(body), &job); err != nil || job.ID == "" {
		t.Fatalf("not a job: %s", body)
	}
	for range 100 {
		rec := do(h, "GET", "/api/v1/jobs", "", c)
		if s := rec.Body.String(); strings.Contains(s, job.ID) && !strings.Contains(s, `"running"`) {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the job did not end")
	return ""
}

func TestCreateContainer(t *testing.T) {
	mux, calls := dockerMux(false)
	h, _ := engineServer(t, mux)
	admin := signIn(t, h, "onur")
	for body, want := range map[string]int{
		`{"name":"web","image":"nginx"}`:                  http.StatusConflict, // taken
		`{"name":"x","image":"nginx","memoryMiB":999999}`: http.StatusUnprocessableEntity,
		`{"name":"x","image":"nginx","cpus":64}`:          http.StatusUnprocessableEntity,
		`{"name":"x","image":"--privileged"}`:             http.StatusUnprocessableEntity,
		`{"name":"x","image":"nginx","privileged":true}`:  http.StatusBadRequest,
	} {
		if rec := do(h, "POST", "/api/v1/containers/docker", body, admin); rec.Code != want {
			t.Errorf("%s = %d %s, want %d", body, rec.Code, rec.Body, want)
		}
	}
	rec := do(h, "POST", "/api/v1/containers/docker", `{"name":"shop","image":"nginx","restart":"always"}`, admin)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if s := waitJob(t, h, admin, rec.Body.String()); strings.Contains(s, "allocated") || !calls.has("fromImage=docker.io%2Flibrary%2Fnginx%3Alatest") || !calls.has("POST /containers/new/start") {
		t.Errorf("job %s, calls %q", s, calls.calls)
	}
	if rec = do(h, "POST", "/api/v1/containers/podman", `{"name":"x","image":"nginx"}`, admin); rec.Code != http.StatusConflict {
		t.Errorf("an engine that is not there: %d", rec.Code)
	}
}

func TestCreateContainerCleansUpAfterAFailedStart(t *testing.T) {
	mux, calls := dockerMux(true)
	h, _ := engineServer(t, mux)
	admin := signIn(t, h, "onur")
	rec := do(h, "POST", "/api/v1/containers/docker", `{"name":"shop","image":"nginx"}`, admin)
	if s := waitJob(t, h, admin, rec.Body.String()); !strings.Contains(s, "port is already allocated") {
		t.Errorf("job = %s", s)
	}
	if !calls.has("DELETE /containers/new?force=true") {
		t.Errorf("left behind: %q", calls.calls)
	}
}

func TestContainerShell(t *testing.T) {
	mux, _ := dockerMux(false)
	mux.HandleFunc("POST /containers/abc/exec", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"Id":"ex1"}`) })
	resized := make(chan string, 1)
	mux.HandleFunc("POST /exec/ex1/resize", func(_ http.ResponseWriter, r *http.Request) { resized <- r.URL.RawQuery })
	mux.HandleFunc("POST /exec/ex1/start", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_, _ = io.WriteString(c, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n# ")
		buf := make([]byte, 4)
		_, _ = io.ReadFull(rw, buf)
		_, _ = c.Write(append([]byte("got "), buf...))
	})
	h, log := engineServer(t, mux)
	admin := signIn(t, h, "onur")
	srv := newLocalServer(t, h)
	ctx := t.Context()
	ws, _, err := websocket.Dial(ctx, srv+"/api/v1/containers/docker/abc/shell", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {admin.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_ = ws.Write(ctx, websocket.MessageText, []byte(`{"cols":100,"rows":30}`))
	if q := <-resized; q != "h=30&w=100" {
		t.Errorf("resize = %s", q)
	}
	_ = ws.Write(ctx, websocket.MessageBinary, []byte("ls -"))
	out := ""
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Errorf("closed with %v", err)
			}
			break
		}
		out += string(b)
	}
	if out != "# got ls -" {
		t.Errorf("shell = %q", out)
	}
	found := false
	for _, e := range log.List(50, activity.Filter{}) {
		found = found || strings.HasSuffix(e.Path, "/shell") && e.User == "onur"
	}
	if !found {
		t.Error("the shell is not in the activity log")
	}
}

func newLocalServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}
