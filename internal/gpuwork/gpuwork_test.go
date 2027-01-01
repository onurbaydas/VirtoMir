package gpuwork

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hostinfo"
)

// fakeEngine keeps containers in memory; every image is there.
type fakeEngine struct {
	engines.Engine
	mu sync.Mutex
	cs map[string]*engines.Detail
}

func (f *fakeEngine) Images(context.Context) ([]engines.Image, error) {
	return []engines.Image{{Tags: []string{"ollama/ollama:latest", "ollama/ollama:rocm", "train:1", "alpine:latest"}}}, nil
}
func (f *fakeEngine) Pull(context.Context, string, func(string)) error {
	return errors.New("no network")
}
func (f *fakeEngine) Containers(context.Context) ([]engines.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []engines.Container
	for _, c := range f.cs {
		out = append(out, c.Container)
	}
	return out, nil
}
func (f *fakeEngine) Container(_ context.Context, id string) (engines.Detail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.cs[id]; ok {
		return *c, nil
	}
	return engines.Detail{}, engines.ErrNotFound
}
func (f *fakeEngine) Create(_ context.Context, s engines.Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cs[s.Name] = &engines.Detail{Container: engines.Container{ID: s.Name, Name: s.Name, State: "created"}, Labels: s.Labels, Mounts: s.Mounts, Env: s.Devices}
	return s.Name, nil
}
func (f *fakeEngine) Action(_ context.Context, id, what string) error {
	f.set(id, map[string]string{"start": "running", "stop": "exited"}[what], 0)
	return nil
}
func (f *fakeEngine) Remove(_ context.Context, id string, _, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.cs, id)
	return nil
}
func (f *fakeEngine) set(id, state string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cs[id].State, f.cs[id].ExitCode = state, code
}
func (f *fakeEngine) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cs[name] != nil
}

func num(v float64) *float64 { return &v }

func nvidia(addr string, mib float64, usedBy ...string) hostinfo.GPU {
	return hostinfo.GPU{Address: addr, Vendor: "NVIDIA", Name: "RTX", Driver: "nvidia", Telemetry: "nvidia-smi", MemTotalMiB: num(mib), UsedBy: usedBy}
}

type noRun struct{}

func (noRun) Run(_ context.Context, name string, _ ...string) ([]byte, error) {
	if name != "ldconfig" {
		return nil, errors.New("not expected: " + name)
	}
	return []byte("1 libs\n\tlibcuda.so.1 (libc6,x86-64) => /lib64/libcuda.so.1\n\tlibcuda.so.1 (libc6) => /lib/libcuda.so.1\n\tlibnvidia-gpucomp.so.1.2 (libc6,x86-64) => /lib64/libcuda.so.1\n\tlibc.so.6 (libc6,x86-64) => /lib64/libc.so.6\n"), nil
}

// fakeHost has the device files of two NVIDIA cards and one of AMD.
func fakeHost(t *testing.T) Host {
	t.Helper()
	root := t.TempDir()
	for p, text := range map[string]string{
		"proc/driver/nvidia/gpus/0000:01:00.0/information": "Model: x\nDevice Minor: \t 0\n",
		"proc/driver/nvidia/gpus/0000:02:00.0/information": "Device Minor:   1\n",
		"dev/nvidiactl": "", "dev/nvidia-uvm": "", "dev/kfd": "", "lib64/libcuda.so.5": "", "usr/bin/nvidia-smi": "",
		"sys/bus/pci/devices/0000:03:00.0/drm/renderD130/dev": "",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("libcuda.so.5", filepath.Join(root, "lib64/libcuda.so.1")); err != nil {
		t.Fatal(err)
	}
	return Host{Root: root, Run: noRun{}}
}

func service(t *testing.T, gpus ...hostinfo.GPU) (*Service, *fakeEngine) {
	t.Helper()
	s, err := Open(t.TempDir(), engines.Host(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeEngine{cs: map[string]*engines.Detail{}}
	s.engine = func(context.Context, string) (engines.Engine, string, error) { return f, engines.Podman, nil }
	s.GPUs = func(context.Context) []hostinfo.GPU { return gpus }
	s.host = fakeHost(t)
	return s, f
}

func TestAccess(t *testing.T) {
	h := fakeHost(t)
	a, err := h.Access(t.Context(), []Card{{Address: "0000:02:00.0", Vendor: "NVIDIA"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Devices, []string{"/dev/nvidia-uvm", "/dev/nvidia1", "/dev/nvidiactl"}) {
		t.Errorf("only the card that was given: %v", a.Devices)
	}
	n := 0
	for _, m := range a.Mounts {
		if strings.HasSuffix(m.Target, "/libcuda.so.1") {
			n++
			if !strings.HasSuffix(m.Source, "/lib64/libcuda.so.5") || !m.ReadOnly {
				t.Errorf("the library itself, read-only: %+v", m)
			}
		}
		if strings.Contains(m.Target, "libc.so") {
			t.Errorf("nothing but the driver: %+v", m)
		}
	}
	if n != 2 {
		t.Errorf("for both kinds of images: %+v", a.Mounts)
	}
	if a, err = h.Access(t.Context(), []Card{{Address: "0000:03:00.0", Vendor: "AMD"}}); err != nil || !slices.Equal(a.Devices, []string{"/dev/dri/renderD130", "/dev/kfd"}) {
		t.Errorf("%+v %v", a, err)
	}
}

func TestCards(t *testing.T) {
	cs := cardsOf([]hostinfo.GPU{nvidia("a", 1), nvidia("b", 1, "win11"), {Address: "c", Vendor: "NVIDIA", Driver: "nouveau"}, {Address: "d", Vendor: "AMD", Driver: "vfio-pci"}, {Address: "e", Vendor: "QEMU"}})
	if len(cs) != 4 || !cs[0].Usable || cs[1].Usable || cs[1].Machine != "win11" || cs[2].Usable || cs[3].Usable || cs[3].Why == "" {
		t.Errorf("%+v", cs)
	}
}

// settle looks until no job is between two states.
func settle(t *testing.T, s *Service) {
	t.Helper()
	for range 200 {
		s.Look(t.Context())
		if !slices.ContainsFunc(s.Jobs(), func(j Job) bool { return j.State == Fetching }) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("a job never started")
}

func add(t *testing.T, s *Service, name, by string, change func(*Job)) Job {
	t.Helper()
	j := Job{Name: name, Image: "train:1"}
	if change != nil {
		change(&j)
	}
	j, err := s.Add(t.Context(), j, by)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func stateOf(t *testing.T, s *Service, id string) Job {
	t.Helper()
	j, err := s.Job(id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestQueue(t *testing.T) {
	s, f := service(t, nvidia("0000:01:00.0", 8000), nvidia("0000:02:00.0", 24000))
	clock := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	small := add(t, s, "small", "ayse", nil)
	settle(t, s)
	if j := stateOf(t, s, small.ID); j.State != Running || !slices.Equal(j.Cards, []string{"0000:01:00.0"}) {
		t.Fatalf("the smallest card that does: %+v", j)
	}
	both := add(t, s, "both", "ayse", func(j *Job) { j.GPUs = 2 })
	late := add(t, s, "late", "ayse", nil)
	settle(t, s)
	if j := stateOf(t, s, both.ID); j.State != Waiting || !strings.Contains(j.Message, "the job small") {
		t.Errorf("%+v", j)
	}
	if j := stateOf(t, s, late.ID); j.State != Waiting || !strings.Contains(j.Message, "behind both") {
		t.Errorf("a small job must not pass one that waits for two cards: %+v", j)
	}
	f.set(small.container(), "exited", 3)
	settle(t, s)
	if j := stateOf(t, s, small.ID); j.State != Failed || j.ExitCode != 3 {
		t.Errorf("%+v", j)
	}
	if j := stateOf(t, s, both.ID); j.State != Running || len(j.Cards) != 2 {
		t.Errorf("%+v", j)
	}
	// Stopping a running one frees its cards for the next.
	if err := s.Stop(t.Context(), both.ID); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	settle(t, s)
	if stateOf(t, s, both.ID).State != Cancelled || stateOf(t, s, late.ID).State != Running {
		t.Errorf("%+v", s.Jobs())
	}
	// A second time forgets it, with its container.
	if err := s.Stop(t.Context(), both.ID); err != nil || f.has(both.container()) {
		t.Errorf("%v", err)
	}
	if _, err := s.Job(both.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("%v", err)
	}
	// Too long.
	long := add(t, s, "long", "ayse", func(j *Job) { j.MaxMinutes = 1 })
	settle(t, s)
	clock = clock.Add(2 * time.Minute)
	settle(t, s)
	if j := stateOf(t, s, long.ID); j.State != Failed || !strings.Contains(j.Message, "longer") {
		t.Errorf("%+v", j)
	}
}

func TestOrder(t *testing.T) {
	at := func(n int) time.Time { return time.Unix(int64(n), 0) }
	line := order([]Job{
		{ID: "r", By: "a", State: Running},
		{ID: "a1", By: "a", State: Waiting, Created: at(1)}, {ID: "b1", By: "b", State: Waiting, Created: at(2)},
		{ID: "b2", By: "b", State: Waiting, Created: at(3)}, {ID: "u", By: "a", State: Waiting, Urgent: true, Created: at(4)},
	})
	got := ""
	for _, j := range line {
		got += j.ID + " "
	}
	if got != "u b1 b2 a1 " {
		t.Errorf("urgent, then who has the fewest: %s", got)
	}
}

func TestAddRefuses(t *testing.T) {
	s, _ := service(t, nvidia("0000:01:00.0", 8000), nvidia("0000:02:00.0", 8000, "win11"))
	s.Size = func() (int64, int) { return 1000, 4 }
	for what, j := range map[string]Job{
		"more cards than there are": {Image: "x", GPUs: 3}, "a larger card": {Image: "x", MinCardMiB: 9000}, "no image": {}, "more memory": {Image: "x", MemoryMiB: 2000},
		"a folder outside": {Image: "x", Folder: "../etc"}, "a bad variable": {Image: "x", Env: []string{"no"}},
	} {
		if _, err := s.Add(t.Context(), j, "a"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// A card that a machine has now may come back.
	if j, err := s.Add(t.Context(), Job{Image: "nvcr.io/nvidia/pytorch:25", GPUs: 2}, "a"); err != nil || j.Name != "pytorch" {
		t.Errorf("%+v %v", j, err)
	}
}

func TestModelServerYields(t *testing.T) {
	s, f := service(t, nvidia("0000:01:00.0", 8000))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"version":"1"}`)) }))
	defer srv.Close()
	set := ModelSettings{On: true, Cards: []string{"0000:01:00.0"}}
	if err := s.SetModels(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	port := srv.Listener.Addr().(interface{ String() string }).String()
	_, _ = s.models.Change(func(m *ModelSettings) error {
		m.Port = 0
		for _, c := range port[strings.LastIndex(port, ":")+1:] {
			m.Port = m.Port*10 + int(c-'0')
		}
		return nil
	})
	s.Look(t.Context())
	s.Look(t.Context())
	if st := s.Models(t.Context()); st.State != "running" {
		t.Fatalf("%+v", st)
	}
	j := add(t, s, "train", "a", nil)
	settle(t, s)
	if x := stateOf(t, s, j.ID); x.State != Waiting || !strings.Contains(x.Message, "model server") {
		t.Errorf("the server keeps its card: %+v", x)
	}
	set.Yield = true
	if err := s.SetModels(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	settle(t, s)
	s.Look(t.Context())
	if x := stateOf(t, s, j.ID); x.State != Running || f.has(serverName) {
		t.Errorf("%+v", x)
	}
	if st := s.Models(t.Context()); st.State != "stepped-aside" || !errors.Is(s.ready(), ErrBusy) {
		t.Errorf("%+v", st)
	}
	f.set(j.container(), "exited", 0)
	s.Look(t.Context())
	s.Look(t.Context())
	if st := s.Models(t.Context()); st.State != "running" || stateOf(t, s, j.ID).State != Done {
		t.Errorf("it comes back: %+v", st)
	}
	if err := s.SetModels(t.Context(), ModelSettings{}); err != nil {
		t.Fatal(err)
	}
	s.Look(t.Context())
	if f.has(serverName) {
		t.Error("switched off, its container is gone")
	}
}

func TestForeignContainerStays(t *testing.T) {
	s, f := service(t, nvidia("0000:01:00.0", 8000))
	f.cs[serverName] = &engines.Detail{Container: engines.Container{ID: serverName, Name: serverName, State: "exited"}}
	if err := s.SetModels(t.Context(), ModelSettings{On: true}); err != nil {
		t.Fatal(err)
	}
	s.Look(t.Context())
	if st := s.Models(t.Context()); st.State != "failed" || !f.has(serverName) {
		t.Errorf("%+v", st)
	}
}

func TestProxy(t *testing.T) {
	s, _ := service(t)
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r; _, _ = w.Write([]byte("{}")) }))
	defer srv.Close()
	a := srv.Listener.Addr().String()
	_, _ = s.models.Change(func(m *ModelSettings) error {
		m.On = true
		for _, c := range a[strings.LastIndex(a, ":")+1:] {
			m.Port = m.Port*10 + int(c-'0')
		}
		return nil
	})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/models/v1/chat/completions", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer secret")
	r.Header.Set("Cookie", "session=secret")
	if err := s.Proxy(httptest.NewRecorder(), r, "chat/completions"); !errors.Is(err, ErrBusy) {
		t.Errorf("not ready yet: %v", err)
	}
	s.serving = "running"
	if err := s.Proxy(httptest.NewRecorder(), r, "chat/completions"); err != nil || got == nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/v1/chat/completions" || got.Header.Get("Authorization") != "" || got.Header.Get("Cookie") != "" {
		t.Errorf("%s %v", got.URL.Path, got.Header)
	}
}

func TestFitsAndProgress(t *testing.T) {
	for _, c := range []struct {
		gb   float64
		card float64
		host int64
		want string
	}{{2, 4096, 32000, "card"}, {5, 4096, 32000, "partly"}, {5, 0, 32000, "processor"}, {65, 4096, 32000, "no"}} {
		if got := fits(int64(c.gb*1e9), c.card, c.host); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
	if err := pullProgress(strings.NewReader("{\"status\":\"pulling\",\"total\":2000000000,\"completed\":1000000000}\n"), func(string) {}); err == nil {
		t.Error("cut off is not complete")
	}
	if err := pullProgress(strings.NewReader("{\"error\":\"file does not exist\"}\n"), func(string) {}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Error(err)
	}
	if err := pullProgress(strings.NewReader("{\"status\":\"success\"}\n"), func(string) {}); err != nil {
		t.Error(err)
	}
	if checkModelName("qwen3:8b") != nil || checkModelName("hf.co/a/b:Q4_K_M") != nil || checkModelName("../x") == nil {
		t.Error("model names")
	}
}

// TestLiveGPU uses a real card through a real engine: VIRTOMIR_LIVE_GPU=<Podman's or Docker's
// socket>. It makes virtomir-job-* only, and removes it.
func TestLiveGPU(t *testing.T) {
	socket := os.Getenv("VIRTOMIR_LIVE_GPU")
	if socket == "" {
		t.Skip("set VIRTOMIR_LIVE_GPU to the socket of Podman")
	}
	m := engines.Host()
	m.PodmanSocket, m.DockerSocket = socket, "/nowhere"
	s, err := Open(t.TempDir(), m, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s.GPUs = (&hostinfo.Reader{Root: "/"}).GPUs
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	go s.Run(ctx)
	j, err := s.Add(ctx, Job{Image: "debian:13", Command: []string{"sh", "-c", "nvidia-smi -L; echo kept >> /data/x; wc -l < /data/x"}, Folder: "live-test"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	for j.open() && ctx.Err() == nil {
		time.Sleep(300 * time.Millisecond)
		j = stateOf(t, s, j.ID)
	}
	var out strings.Builder
	err = s.Logs(ctx, j.ID, engines.LogOptions{Tail: 50}, &out)
	t.Logf("%+v %v\n%s", j, err, out.String())
	if j.State != Done || !strings.Contains(out.String(), "GPU 0:") {
		t.Error("the job did not see the card")
	}
	if err := s.Stop(ctx, j.ID); err != nil {
		t.Error(err)
	}
}

// TestLiveModels runs the whole life of a model server the same way. It needs the image of
// Ollama and downloads a small model (500 MB); it removes its container, not the volume.
func TestLiveModels(t *testing.T) {
	socket := os.Getenv("VIRTOMIR_LIVE_MODELS")
	if socket == "" {
		t.Skip("set VIRTOMIR_LIVE_MODELS to the socket of Podman")
	}
	m := engines.Host()
	m.PodmanSocket, m.DockerSocket = socket, "/nowhere"
	s, err := Open(t.TempDir(), m, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s.GPUs = (&hostinfo.Reader{Root: "/"}).GPUs
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	var cards []string
	for _, c := range s.Cards(ctx) {
		if c.Usable {
			cards = append(cards, c.Address)
		}
	}
	if err := s.FetchServer(ctx, cards, false, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModels(ctx, ModelSettings{On: true, Cards: cards}); err != nil {
		t.Fatal(err)
	}
	for s.ready() != nil && ctx.Err() == nil {
		s.Look(ctx)
		time.Sleep(500 * time.Millisecond)
	}
	if err := s.FetchModel(ctx, "qwen3:0.6b", func(string) {}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/x", strings.NewReader(`{"model":"qwen3:0.6b","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`))
	if err := s.Proxy(w, r, "chat/completions"); err != nil || w.Code != 200 {
		t.Errorf("%v %d %s", err, w.Code, w.Body)
	}
	st := s.Models(ctx)
	st.Suggestions = nil
	t.Logf("%+v\n%s", st, w.Body)
	if len(st.Models) == 0 || !st.Models[0].Loaded || len(cards) > 0 && st.Models[0].OnCard == 0 {
		t.Error("the model is not on the card")
	}
	if err := s.SetModels(ctx, ModelSettings{}); err != nil {
		t.Error(err)
	}
	s.Look(ctx)
	if _, ok, _ := find(ctx, must(m.Engine(engines.Podman)), serverName); ok {
		t.Error("its container is still there")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
