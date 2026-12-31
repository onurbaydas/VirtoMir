package engines

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func itoa(n int) string { return strconv.Itoa(n) }

// fakeDocker answers like an engine on a UNIX socket and remembers the calls.
func fakeDocker(t *testing.T, id string, routes map[string]string) (*socketEngine, *[]string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	calls := &[]string{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*calls = append(*calls, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		a, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"No such container: x"}`))
			return
		}
		if code, rest, ok := strings.Cut(a, "|"); ok {
			n, _ := strconv.Atoi(code)
			w.WriteHeader(n)
			a = rest
		}
		_, _ = w.Write([]byte(a))
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return newSocketEngine(nil, id, id, sock, func() bool { return true }), calls
}

const inspectWeb = `{"Id":"abc","Name":"/web","Created":"2026-12-01T10:00:00.5Z","Path":"nginx","Args":["-g","daemon off;"],
 "State":{"Status":"running","ExitCode":0,"StartedAt":"2026-12-02T10:00:00Z","FinishedAt":"0001-01-01T00:00:00Z","Health":{"Status":"healthy"}},
 "Config":{"Image":"docker.io/library/nginx:1.29","Cmd":["nginx","-g","daemon off;"],"Env":["PASSWORD=secret","EMPTY="],"Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web"}},
 "HostConfig":{"NetworkMode":"shop","Memory":67108864,"CpuQuota":50000,"CpuPeriod":100000,"RestartPolicy":{"Name":"always"}},
 "Mounts":[{"Type":"volume","Name":"data","Source":"/var/lib/docker/volumes/data/_data","Destination":"/data","RW":true}],
 "NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"},{"HostIp":"::","HostPort":"8080"}],"443/tcp":null},"Networks":{"shop":{"IPAddress":"172.18.0.2"}}}}`

func TestSocketContainers(t *testing.T) {
	e, _ := fakeDocker(t, Docker, map[string]string{
		"GET /containers/json": `[{"Id":"abc","Names":["/web"],"Image":"nginx","State":"running","Status":"Up 2 hours (unhealthy)","Created":1700000000,
		  "Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"IP":"::","PrivatePort":80,"PublicPort":8080,"Type":"tcp"}],"Labels":{"com.docker.compose.project":"shop"}},
		 {"Id":"def","Names":["/ceph-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-osd-0"],"State":"exited","Status":"Exited (137) 3 minutes ago"}]`,
		"GET /containers/abc/json": inspectWeb,
	})
	cs, err := e.Containers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if c := cs[0]; c.Name != "web" || c.Health != "unhealthy" || c.Stack != "shop" || !slices.Equal(c.Ports, []Port{{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}}) {
		t.Errorf("web = %+v", c)
	}
	if c := cs[1]; c.ExitCode != 137 || c.ManagedBy != "ceph" || !errors.Is(Changeable(c), ErrBusy) {
		t.Errorf("osd = %+v", c)
	}
	d, err := e.Container(t.Context(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if d.Image != "nginx:1.29" || len(d.Arguments) != 3 || d.Health != "healthy" || d.Service != "web" || d.CPUs != 0.5 || d.MemoryMiB != 64 || !d.Finished.IsZero() ||
		!reflect.DeepEqual(d.Mounts, []Mount{{Type: "volume", Source: "data", Target: "/data"}}) || d.Networks[0].Address != "172.18.0.2" || len(d.Ports) != 2 {
		t.Errorf("detail = %+v", d)
	}
	if err := Changeable(d.Container); err != nil {
		t.Error(err)
	}
	d.MaskEnv()
	if strings.Contains(strings.Join(d.Env, " "), "secret") || !strings.HasPrefix(d.Env[0], "PASSWORD=") {
		t.Errorf("env = %q", d.Env)
	}
	if _, err := e.Container(t.Context(), "gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("gone: %v", err)
	}
	for _, id := range []string{"../images/json", "a/b", "", "-x", "a?b"} {
		if _, err := e.Container(t.Context(), id); !errors.Is(err, ErrInvalid) {
			t.Errorf("id %q: %v", id, err)
		}
	}
}

func TestSocketErrorsKeepTheEnginesWords(t *testing.T) {
	e, _ := fakeDocker(t, Docker, map[string]string{
		"POST /containers/create":    `409|{"message":"Conflict. The container name \"/web\" is already in use"}`,
		"POST /containers/abc/start": `500|{"message":"port is already allocated"}`,
		"DELETE /volumes/data":       `409|{"message":"volume is in use"}`,
	})
	if _, err := e.Create(t.Context(), Spec{Name: "web"}); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "already in use") {
		t.Error(err)
	}
	if err := e.Action(t.Context(), "abc", "start"); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "port is already allocated") {
		t.Error(err)
	}
	if err := e.RemoveVolume(t.Context(), "data"); !errors.Is(err, ErrBusy) {
		t.Error(err)
	}
	if err := e.Action(t.Context(), "abc", "exec"); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if err := e.RemoveNetwork(t.Context(), "bridge"); !errors.Is(err, ErrBusy) {
		t.Errorf("built-in network: %v", err)
	}
}

func TestUpdateNeverPretendsToLiftALimit(t *testing.T) {
	e, calls := fakeDocker(t, Docker, map[string]string{
		"GET /containers/abc/json":    inspectWeb,
		"POST /containers/abc/update": `{}`,
	})
	if err := e.Update(t.Context(), "abc", Settings{Restart: "always", MemoryMiB: 128}); !errors.Is(err, ErrBusy) {
		t.Errorf("CPU limit lifted: %v", err)
	}
	if err := e.Update(t.Context(), "abc", Settings{Restart: "no", MemoryMiB: 128, CPUs: 1}); err != nil {
		t.Error(err)
	}
	if last := (*calls)[len(*calls)-1]; !strings.Contains(last, `"Memory":134217728`) || !strings.Contains(last, `"NanoCpus":1000000000`) || !strings.Contains(last, `"Name":"no"`) {
		t.Errorf("last call = %s", last)
	}
	old, _ := fakeDocker(t, Podman, map[string]string{"GET /containers/abc/json": inspectWeb})
	if err := old.Update(t.Context(), "abc", Settings{Restart: "always", MemoryMiB: 128, CPUs: 1}); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "Podman to 5") {
		t.Errorf("an old Podman: %v", err)
	}
}

func TestInfoTellsPodmanOnDockersSocket(t *testing.T) {
	podman := map[string]string{"GET /version": `{"Version":"5.4.0","Components":[{"Name":"Podman Engine"}]}`}
	d, _ := fakeDocker(t, Docker, podman)
	if i := d.Info(t.Context()); i.State != "missing" {
		t.Errorf("podman-docker: %+v", i)
	}
	p, _ := fakeDocker(t, Podman, podman)
	if i := p.Info(t.Context()); i.State != "running" || i.Version != "5.4.0" {
		t.Errorf("podman: %+v", i)
	}
	off := newSocketEngine(nil, Docker, "Docker", filepath.Join(t.TempDir(), "none"), func() bool { return true })
	if i := off.Info(t.Context()); i.State != "stopped" {
		t.Errorf("off: %+v", i)
	}
}

func TestDemux(t *testing.T) {
	var in bytes.Buffer
	frame := func(stream byte, s string) {
		h := [8]byte{stream}
		binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
		in.Write(h[:])
		in.WriteString(s)
	}
	frame(1, "out\n")
	frame(2, "err\n")
	in.Write([]byte{1, 0, 0}) // cut off
	var out bytes.Buffer
	if err := demux(&out, &in); err != nil || out.String() != "out\nerr\n" {
		t.Errorf("%q %v", out.String(), err)
	}
}

func TestPullProgress(t *testing.T) {
	var said []string
	ok := `{"id":"a","status":"Downloading","progressDetail":{"current":1048576,"total":4194304}}
{"id":"a","status":"Pull complete"}`
	if err := pullProgress(strings.NewReader(ok), func(s string) { said = append(said, s) }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(said, []string{"1 of 4 MiB downloaded", "4 of 4 MiB downloaded"}) {
		t.Errorf("said %q", said)
	}
	// The engine answers 200 and fails inside the stream.
	if err := pullProgress(strings.NewReader(`{"status":"Pulling"}{"error":"manifest unknown"}`), func(string) {}); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("failed pull: %v", err)
	}
}

func TestStatsMeasuresBetweenCalls(t *testing.T) {
	e := newSocketEngine(nil, Docker, "Docker", "", nil)
	at := time.Unix(1000, 0)
	raw := func(sec int, cpu uint64) (r rawStats) {
		r.Read = at.Add(time.Duration(sec) * time.Second)
		r.CPUStats.CPUUsage.TotalUsage = cpu
		r.MemoryStats.Usage = 300
		r.MemoryStats.Stats = map[string]uint64{"inactive_file": 100}
		return r
	}
	if s := e.sample("a", raw(0, 5e8)); s.CPUPercent != nil || s.MemoryBytes != 200 {
		t.Errorf("first = %+v", s)
	}
	if s := e.sample("a", raw(2, 35e8)); s.CPUPercent == nil || *s.CPUPercent != 150 {
		t.Errorf("second = %+v", s)
	}
	if s := e.sample("a", raw(3, 1)); s.CPUPercent != nil { // restarted: the counter began again
		t.Errorf("after a restart = %v", *s.CPUPercent)
	}
}

func TestNormalizeRef(t *testing.T) {
	for in, want := range map[string]string{
		"nginx": "docker.io/library/nginx:latest", " nginx:1.29 ": "docker.io/library/nginx:1.29", "grafana/grafana": "docker.io/grafana/grafana:latest",
		"docker.io/nginx": "docker.io/library/nginx:latest", "ghcr.io/a/b:1": "ghcr.io/a/b:1", "localhost:5000/x": "localhost:5000/x:latest", "localhost/x": "localhost/x:latest",
		"a@sha256:0123": "docker.io/library/a@sha256:0123",
	} {
		if got, err := NormalizeRef(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-v", "a b", "a//b", "a:", "a/", "$(x)", "--privileged"} {
		if got, err := NormalizeRef(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q = %q, %v", bad, got, err)
		}
	}
}

func TestSpecCheck(t *testing.T) {
	good := func() Spec {
		return Spec{Name: "web", Image: "nginx", Ports: []Port{{HostPort: 80, ContainerPort: 80}}, Mounts: []Mount{{Type: "bind", Source: "/srv", Target: "/data"}}}
	}
	s := good()
	if err := s.Check(1024, 4); err != nil || s.Restart != "no" || s.Ports[0].Protocol != "tcp" {
		t.Errorf("%+v %v", s, err)
	}
	for what, change := range map[string]func(*Spec){
		"an option as a name":     func(s *Spec) { s.Name = "--privileged" },
		"an option as a network":  func(s *Spec) { s.Network = "--x" },
		"more memory than a host": func(s *Spec) { s.MemoryMiB = 2048 },
		"more CPUs than a host":   func(s *Spec) { s.CPUs = 5 },
		"unknown policy":          func(s *Spec) { s.Restart = "sometimes" },
		"port 0":                  func(s *Spec) { s.Ports[0].HostPort = 0 },
		"a port twice":            func(s *Spec) { s.Ports = append(s.Ports, s.Ports[0]) },
		"a bad address":           func(s *Spec) { s.Ports[0].HostIP = "x" },
		"a mount over /":          func(s *Spec) { s.Mounts[0].Target = "/x/.." },
		"a mount option":          func(s *Spec) { s.Mounts[0].Target = "/x,bind-propagation=shared" },
		"a relative folder":       func(s *Spec) { s.Mounts[0].Source = "srv" },
		"env without a value":     func(s *Spec) { s.Env = []string{"X"} },
	} {
		s := good()
		change(&s)
		if err := s.Check(1024, 4); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// fakeCLI answers nerdctl and ctr by the words after --namespace <ns>.
type fakeCLI struct {
	answers map[string]string
	calls   []string
}

func (f *fakeCLI) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	for k, v := range f.answers {
		if strings.Contains(line, k) {
			if msg, ok := strings.CutPrefix(v, "error:"); ok {
				return nil, errors.New(msg)
			}
			return []byte(v), nil
		}
	}
	return nil, errors.New("unexpected: " + line)
}

func TestContainerdWithoutNerdctlIsReadOnly(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{
		"version":                           "Client:\n  Version:  v2.0.0\n\nServer:\n  Version:  v2.2.1\n  Revision: x\n",
		"namespaces ls":                     "default\nk8s.io\nmoby\n",
		"--namespace default containers ls": "CONTAINER    IMAGE                              RUNTIME\nweb          docker.io/library/nginx:latest     io.containerd.runc.v2\nold  docker.io/library/a:1 x\n",
		"--namespace default tasks ls":      "TASK    PID     STATUS\nweb     1234    RUNNING\n",
		"--namespace k8s.io containers ls":  "CONTAINER IMAGE RUNTIME\n" + strings.Repeat("ab", 32) + " registry.k8s.io/pause:3.10 x\n",
		"--namespace k8s.io tasks ls":       "TASK PID STATUS\n",
	}}
	e := &nerdctl{run: cli, has: func(c string) bool { return c != "nerdctl" }, socket: "/s"}
	if i := e.Info(t.Context()); i.State != "running" || i.Version != "2.2.1" || !i.ReadOnly || i.Message == "" {
		t.Errorf("info = %+v", i)
	}
	cs, err := e.Containers(t.Context())
	if err != nil || len(cs) != 3 {
		t.Fatalf("%+v %v", cs, err)
	}
	if cs[0].ID != "default:web" || cs[0].State != "running" || cs[0].Image != "nginx:latest" || cs[1].State != "exited" {
		t.Errorf("default = %+v", cs[:2])
	}
	if cs[2].ManagedBy != "kubernetes" || cs[2].Name != "abababababab" {
		t.Errorf("k8s = %+v", cs[2])
	}
	if err := e.Action(t.Context(), "default:web", "stop"); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "nerdctl") {
		t.Errorf("stop: %v", err)
	}
}

func TestNerdctlCommandLines(t *testing.T) {
	s := Spec{Name: "web", Image: "nginx", Env: []string{"A=b c"}, Network: "shop", Command: []string{"sh", "-c", "x"},
		Ports:  []Port{{HostIP: "::1", HostPort: 8080, ContainerPort: 80}},
		Mounts: []Mount{{Type: "volume", Source: "data", Target: "/data", ReadOnly: true}}, Settings: Settings{Restart: "always", MemoryMiB: 64, CPUs: 0.5}}
	if err := s.Check(0, 0); err != nil {
		t.Fatal(err)
	}
	want := []string{"create", "--pull=never", "--name=web", "--restart=always", "--memory=64m", "--cpus=0.5", "--network=shop", "--env=A=b c",
		"--publish=[::1]:8080:80/tcp", "--mount=type=volume,source=data,target=/data,readonly", "docker.io/library/nginx:latest", "sh", "-c", "x"}
	if got := createArgs(s); !slices.Equal(got, want) {
		t.Errorf("create = %q", got)
	}
	cli := &fakeCLI{answers: map[string]string{
		"stop web": `error:time="2026-12-22T10:00:00Z" level=fatal msg="1 errors:\nno such container: web"`,
		"rm web":   "error:container is running",
	}}
	e := &nerdctl{run: cli, has: func(string) bool { return true }, socket: "/s"}
	if err := e.Action(t.Context(), "default:web", "stop"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stop: %v", err)
	}
	if err := e.Remove(t.Context(), "default:web", false, false); !errors.Is(err, ErrBusy) {
		t.Errorf("rm: %v", err)
	}
	if cli.calls[0] != "nerdctl --address /s --namespace default stop web" {
		t.Errorf("call = %q", cli.calls[0])
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]uint64{"1.5MiB": 1572864, "866 kB": 866000, "12B": 12, "0B": 0, "2GiB": 2 << 30, "": 0, "x": 0, " 7.5GB": 7500000000} {
		if got := parseSize(in); got != want {
			t.Errorf("%q = %d, want %d", in, got, want)
		}
	}
}

func TestStart(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{"systemctl": ""}}
	m := &Manager{Run: cli}
	if err := m.Start(t.Context(), Podman); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cli.calls, []string{"systemctl enable --now podman.socket", "systemctl enable podman-restart.service"}) {
		t.Errorf("calls = %q", cli.calls)
	}
	if err := m.Start(t.Context(), "rkt"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestCollectKeepsTheEnginesThatAnswer(t *testing.T) {
	d, _ := fakeDocker(t, Docker, map[string]string{"GET /version": `{"Version":"29"}`, "GET /containers/json": `[{"Id":"a","Names":["/a"],"State":"running"}]`})
	p, _ := fakeDocker(t, Podman, map[string]string{"GET /version": `{"Version":"5"}`, "GET /containers/json": `500|{"message":"database is locked"}`})
	m := &Manager{Look: func(string) (string, error) { return "", errors.New("no") }}
	m.once.Do(func() { m.all = map[string]Engine{Docker: d, Podman: p, Containerd: &nerdctl{has: m.has}} })
	all, errs := Collect(t.Context(), m, func(ctx context.Context, e Engine) ([]Container, error) { return e.Containers(ctx) })
	if len(all) != 1 || all[0].Name != "a" || !strings.Contains(errs[Podman], "database is locked") || len(errs) != 1 {
		t.Errorf("%+v %v", all, errs)
	}
	if raw, _ := json.Marshal(all[0]); !strings.Contains(string(raw), `"ports":[]`) {
		t.Errorf("json = %s", raw)
	}
}
