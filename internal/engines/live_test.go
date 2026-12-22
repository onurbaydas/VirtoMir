package engines

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLive runs one container through its whole life on the real engines of this machine:
//
//	VIRTOMIR_ENGINES=docker,podman,containerd VIRTOMIR_ENGINES_IMAGE=gcr.io/google-containers/busybox:1.27 go test -run TestLive ./internal/engines
//
// It makes and removes things called virtomir-test-*; everything else is left alone.
func TestLive(t *testing.T) {
	ids, image := os.Getenv("VIRTOMIR_ENGINES"), os.Getenv("VIRTOMIR_ENGINES_IMAGE")
	if ids == "" || image == "" {
		t.Skip("set VIRTOMIR_ENGINES and VIRTOMIR_ENGINES_IMAGE to test the engines of this machine")
	}
	m := Host()
	for _, id := range strings.Split(ids, ",") {
		t.Run(id, func(t *testing.T) { liveEngine(t, m, id, image, 18090+slices.Index(IDs, id)) })
	}
}

func liveEngine(t *testing.T, m *Manager, id, image string, port int) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	e, err := m.Engine(id)
	if err != nil {
		t.Fatal(err)
	}
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if info := e.Info(ctx); info.State != "running" || info.Version == "" || info.ReadOnly {
		t.Fatalf("info = %+v", info)
	}
	const name, vol, netw = "virtomir-test-web", "virtomir-test-data", "virtomir-test-net"
	clean := func() {
		c := context.Background()
		if cs, err := e.Containers(c); err == nil {
			for _, x := range cs {
				if x.Name == name {
					_ = e.Remove(c, x.ID, true, false)
				}
			}
		}
		_ = e.RemoveVolume(c, vol)
		_ = e.RemoveNetwork(c, netw)
	}
	clean()
	t.Cleanup(clean)

	must("pull", e.Pull(ctx, image, func(s string) { t.Log(s) }))
	must("volume", e.CreateVolume(ctx, vol))
	must("network", e.CreateNetwork(ctx, Network{Name: netw, Subnet: "10.213." + string(rune('0'+port%10)) + ".0/24"}))

	spec := Spec{Name: name, Image: image, Env: []string{"GREETING=hello, world=1"}, Network: netw,
		Command:  []string{"sh", "-c", "echo started $GREETING; echo oops >&2; echo page > /data/index.html; exec httpd -f -p 80 -h /data"},
		Ports:    []Port{{HostIP: "127.0.0.1", HostPort: port, ContainerPort: 80}},
		Mounts:   []Mount{{Type: "volume", Source: vol, Target: "/data"}, {Type: "bind", Source: "/etc", Target: "/host-etc", ReadOnly: true}},
		Settings: Settings{Restart: "always", MemoryMiB: 64, CPUs: 0.5}}
	must("check", spec.Check(0, 0))
	cid, err := e.Create(ctx, spec)
	must("create", err)
	must("start", e.Action(ctx, cid, "start"))

	find := func() Container {
		t.Helper()
		cs, err := e.Containers(ctx)
		must("list", err)
		i := slices.IndexFunc(cs, func(c Container) bool { return c.Name == name })
		if i < 0 {
			t.Fatalf("not in the list: %+v", cs)
		}
		return cs[i]
	}
	c := find()
	if c.State != "running" || c.ID != cid || c.Image != ShortRef(spec.Image) || len(c.Ports) != 1 || c.Ports[0].HostPort != port || c.Created.IsZero() {
		t.Errorf("container = %+v (id %s)", c, cid)
	}
	d, err := e.Container(ctx, cid)
	must("detail", err)
	if d.Restart != "always" || d.MemoryMiB != 64 || d.CPUs != 0.5 || len(d.Mounts) != 2 || d.Started.IsZero() || !slices.Contains(d.Env, spec.Env[0]) {
		t.Errorf("detail = %+v", d)
	}
	for _, x := range d.Mounts {
		if x.Target == "/data" && (x.Type != "volume" || x.Source != vol || x.ReadOnly) || x.Target == "/host-etc" && (x.Type != "bind" || !x.ReadOnly) {
			t.Errorf("mount = %+v", x)
		}
	}
	if len(d.Networks) != 1 || d.Networks[0].Address == "" {
		t.Errorf("networks = %+v", d.Networks)
	}

	// The published port answers with what the container wrote on its volume.
	url, page := "http://127.0.0.1:"+itoa(port)+"/", ""
	for range 20 {
		if r, err := http.Get(url); err == nil {
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			page = string(b)
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if page != "page\n" {
		t.Errorf("GET %s = %q", url, page)
	}

	var log bytes.Buffer
	must("logs", e.Logs(ctx, cid, LogOptions{Tail: 100}, &log))
	if s := log.String(); !strings.Contains(s, "started hello, world=1\n") || !strings.Contains(s, "oops\n") {
		t.Errorf("logs = %q", s)
	}
	fctx, stop := context.WithTimeout(ctx, 2*time.Second)
	if err := e.Logs(fctx, cid, LogOptions{Tail: 1, Follow: true}, io.Discard); err != nil {
		t.Errorf("follow logs: %v", err)
	}
	stop()

	term, err := e.Shell(ctx, cid)
	must("shell", err)
	must("resize", term.Resize(100, 30))
	_, err = term.Write([]byte("echo $((40+2))-$(stty size | tr ' ' x); exit\n"))
	must("type", err)
	out := make(chan string)
	go func() { b, _ := io.ReadAll(term); out <- string(b) }()
	select {
	case s := <-out:
		if !strings.Contains(s, "42-30x100") {
			t.Errorf("shell said %q", s)
		}
	case <-time.After(15 * time.Second):
		t.Error("the shell did not end")
	}
	term.Close()

	_, err = e.Stats(ctx)
	must("stats", err)
	time.Sleep(1100 * time.Millisecond)
	st, err := e.Stats(ctx)
	must("stats", err)
	if i := slices.IndexFunc(st, func(s Stats) bool { return s.ID == cid }); i < 0 || st[i].MemoryBytes == 0 || st[i].CPUPercent == nil || st[i].PIDs == 0 {
		t.Errorf("stats = %+v", st)
	}

	want := Settings{Restart: "no", MemoryMiB: 96, CPUs: 1}
	err = e.Update(ctx, cid, want)
	if id == Podman && errors.Is(err, ErrBusy) { // before Podman 5 it says that it cannot
		want = d.Settings
	} else {
		must("update", err)
	}
	if d, err := e.Container(ctx, cid); err != nil || d.Settings != want {
		t.Errorf("after the update: %+v %v", d.Settings, err)
	}
	if err := e.Update(ctx, cid, Settings{Restart: want.Restart}); !errors.Is(err, ErrBusy) {
		t.Errorf("lifting the limits: %v", err)
	}

	for _, s := range [][2]string{{"pause", "paused"}, {"unpause", "running"}, {"restart", "running"}, {"kill", "exited"}} {
		must(s[0], e.Action(ctx, cid, s[0]))
		time.Sleep(300 * time.Millisecond)
		if c := find(); c.State != s[1] {
			t.Errorf("after %s: %s", s[0], c.State)
		}
	}
	if c := find(); c.ExitCode != 137 {
		t.Errorf("exit code after kill = %d", c.ExitCode)
	}

	vs, err := e.Volumes(ctx)
	must("volumes", err)
	if i := slices.IndexFunc(vs, func(v Volume) bool { return v.Name == vol }); i < 0 || !slices.Contains(vs[i].UsedBy, name) || vs[i].Path == "" {
		t.Errorf("volumes = %+v", vs)
	}
	if err := e.RemoveVolume(ctx, vol); !errors.Is(err, ErrBusy) {
		t.Errorf("removing a used volume: %v", err)
	}
	is, err := e.Images(ctx)
	must("images", err)
	if i := slices.IndexFunc(is, func(i Image) bool { return slices.Contains(i.Tags, ShortRef(spec.Image)) }); i < 0 || is[i].SizeBytes < 100_000 || !slices.Contains(is[i].UsedBy, name) {
		t.Errorf("images = %+v", is)
	}
	ns, err := e.Networks(ctx)
	must("networks", err)
	if i := slices.IndexFunc(ns, func(n Network) bool { return n.Name == netw }); i < 0 || !strings.HasPrefix(ns[i].Subnet, "10.213.") || ns[i].BuiltIn {
		t.Errorf("networks = %+v", ns)
	}
	if _, err := e.Create(ctx, spec); !errors.Is(err, ErrBusy) {
		t.Errorf("a name taken: %v", err)
	}

	must("remove", e.Remove(ctx, cid, false, false))
	if _, err := e.Container(ctx, cid); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed container: %v", err)
	}
	must("remove volume", e.RemoveVolume(ctx, vol))
	must("remove network", e.RemoveNetwork(ctx, netw))
}
