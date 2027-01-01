package envs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

const (
	webID = "11111111-1111-1111-1111-111111111111"
	dbID  = "22222222-2222-2222-2222-222222222222"
)

type fakeHost struct {
	mu       sync.Mutex
	doms     []virt.Domain
	nics     map[string][]virt.GroupNIC
	nets     map[string]bool
	calls    []string
	copyErr  error
	startErr string // name of the machine that does not start
	exec     func(uuid, in string) Output
	free     uint64
}

func newHost() *fakeHost {
	return &fakeHost{free: 1 << 20, nets: map[string]bool{},
		doms: []virt.Domain{{UUID: webID, Name: "web", State: virt.StateRunning, MaxMemoryKiB: 1 << 20}, {UUID: dbID, Name: "db", State: virt.StateRunning, MaxMemoryKiB: 1 << 20, Project: "shop"}},
		nics: map[string][]virt.GroupNIC{webID: {{MAC: "52:54:00:00:00:01", Key: "network:default"}}, dbID: {{MAC: "52:54:00:00:00:02", Key: "network:default"}}}}
}

func (f *fakeHost) log(s string) { f.calls = append(f.calls, s) }
func (f *fakeHost) Domains() ([]virt.Domain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.doms), nil
}
func (f *fakeHost) Networks() ([]virt.VNetwork, error) {
	return []virt.VNetwork{{Name: "default", Subnet: "192.168.122.1/24", DHCPStart: "192.168.122.2", DHCPEnd: "192.168.122.254",
		DHCPHosts: []virt.DHCPHost{{MAC: "52:54:00:00:00:02", IP: "192.168.122.20", Name: "db"}}}}, nil
}
func (f *fakeHost) Addresses(context.Context) ([]virt.MachineAddresses, error) {
	return []virt.MachineAddresses{{UUID: webID, NICs: []virt.NICAddress{{MAC: "52:54:00:00:00:01", Addresses: []netip.Addr{netip.MustParseAddr("fd00::1"), netip.MustParseAddr("192.168.122.10")}}}}}, nil
}
func (f *fakeHost) NICs(id string) ([]virt.GroupNIC, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nics[id], nil
}
func (f *fakeHost) CopyGroup(_ context.Context, s virt.GroupSpec, _ func(string)) ([]virt.GroupCopy, time.Time, error) {
	if f.copyErr != nil {
		return nil, time.Time{}, f.copyErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []virt.GroupCopy
	for _, m := range s.Members {
		id := "c" + m.UUID[1:]
		f.doms = append(f.doms, virt.Domain{UUID: id, Name: m.Name, State: virt.StateShutoff})
		for _, n := range f.nics[m.UUID] {
			f.nics[id] = append(f.nics[id], virt.GroupNIC{MAC: n.MAC, Key: "network:" + s.Networks[n.Key]})
		}
		out = append(out, virt.GroupCopy{Source: m.UUID, UUID: id, Name: m.Name, How: virt.CopyReflink})
	}
	return out, time.Now(), nil
}
func (f *fakeHost) CreateSegment(name, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nets[name] = true
	return nil
}
func (f *fakeHost) DeleteNetwork(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.nets, name)
	return nil
}
func (f *fakeHost) Action(id string, a virt.Action) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.doms {
		if d := &f.doms[i]; d.UUID == id {
			f.log(string(a) + " " + d.Name)
			if a == virt.ActionStart && d.Name == f.startErr {
				return errors.New("no room")
			}
			d.State = virt.StateShutoff
			if a == virt.ActionStart {
				d.State = virt.StateRunning
			}
		}
	}
	return nil
}
func (f *fakeHost) Delete(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("delete " + id)
	f.doms = slices.DeleteFunc(f.doms, func(d virt.Domain) bool { return d.UUID == id })
	return nil
}
func (f *fakeHost) Exec(_ context.Context, id string, _ []string, in string) (Output, error) {
	if f.exec != nil {
		return f.exec(id, in), nil
	}
	return Output{}, nil
}
func (f *fakeHost) Snapshot(_, name, _ string) (string, error) { f.log("snapshot"); return name, nil }
func (f *fakeHost) Revert(_, name string) error                { f.log("revert " + name); return nil }
func (f *fakeHost) SetSize(id string, _ int, _ uint64) error   { f.log("size " + id); return nil }
func (f *fakeHost) FreeMemoryMiB() (uint64, error)             { return f.free, nil }

type fakeSpaces struct {
	up   map[string]Space
	dial string
}

func (s *fakeSpaces) Up(_ context.Context, sp Space) error {
	if s.up == nil {
		s.up = map[string]Space{}
	}
	s.up[sp.ID] = sp
	return nil
}
func (s *fakeSpaces) Down(_ context.Context, id string, _ int) error { delete(s.up, id); return nil }
func (s *fakeSpaces) Leases(string) map[string]string                { return nil }
func (s *fakeSpaces) Dial(context.Context, string, string) (net.Conn, error) {
	return net.Dial("tcp", s.dial)
}

func setup(t *testing.T) (*Engine, *fakeHost, *fakeSpaces, Environment) {
	t.Helper()
	st, err := OpenStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	h, sp := newHost(), &fakeSpaces{}
	e := New(st, h, sp, nil)
	e.pause = time.Millisecond
	env, err := st.SaveEnvironment(Environment{Name: "Shop", Members: []Member{{Machine: webID, Group: 1}, {Machine: dbID}}, Operators: true,
		Limits: Limits{MaxCopies: 2, MaxHours: 10}}, "onur")
	if err != nil {
		t.Fatal(err)
	}
	return e, h, sp, env
}

func mustRun(t *testing.T, w Work) {
	t.Helper()
	if err := w(context.Background(), func(string) {}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyKeepsAddressesAndOrder(t *testing.T) {
	e, h, sp, env := setup(t)
	c, w, err := e.Create(context.Background(), Request{Environment: env.ID, Name: "test", Hours: 5, Owner: "op"})
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, w)
	c, _ = e.Store.Copy(c.ID)
	if c.State != Ready || len(c.Networks) != 1 || c.Networks[0].Gateway != "192.168.122.1/24" {
		t.Fatalf("copy %+v", c)
	}
	if hosts := sp.up[c.ID].Hosts[0]; len(hosts) != 2 || hosts[0].Address != "192.168.122.10" || hosts[1].Address != "192.168.122.20" {
		t.Errorf("hosts %+v", hosts)
	}
	if want := []string{"start test-db", "start test-web"}; !slices.Equal(h.calls, want) { // db is in the first group
		t.Errorf("order %v", h.calls)
	}
	if !e.Store.IsCopy("c" + webID[1:]) {
		t.Error("the copy's machine is not known as one")
	}

	// Limits: longest life, copies at the same time, operators only where allowed.
	if _, err := e.Extend(c.ID, 6); !errors.Is(err, ErrRefused) {
		t.Errorf("extended over the limit: %v", err)
	}
	if _, err := e.Extend(c.ID, 5); err != nil {
		t.Error(err)
	}
	if _, _, err := e.Create(context.Background(), Request{Environment: env.ID, Hours: 11}); !errors.Is(err, ErrInvalid) {
		t.Errorf("too long: %v", err)
	}
	h.free = 100
	if _, _, err := e.Create(context.Background(), Request{Environment: env.ID, Hours: 1}); !errors.Is(err, ErrRefused) {
		t.Errorf("memory: %v", err)
	}

	// Its time is over: everything of it goes, nothing of the originals.
	e.now = func() time.Time { return time.Now().Add(11 * time.Hour) }
	e.tick(context.Background(), func(_ string, w Work) { mustRun(t, w) })
	if len(h.doms) != 2 || len(h.nets) != 0 || len(sp.up) != 0 || len(e.Store.Copies()) != 0 {
		t.Errorf("left: %v %v %v %v", h.doms, h.nets, sp.up, e.Store.Copies())
	}
}

func TestFailureIsCleanedUp(t *testing.T) {
	e, h, sp, env := setup(t)
	h.startErr = "bad-web"
	c, w, err := e.Create(context.Background(), Request{Environment: env.ID, Name: "bad", Hours: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := w(context.Background(), func(string) {}); err == nil {
		t.Fatal("no error")
	}
	c, _ = e.Store.Copy(c.ID)
	if c.State != Failed || len(h.doms) != 2 || len(h.nets) != 0 || len(sp.up) != 0 {
		t.Errorf("state %s, left %v %v", c.State, h.doms, h.nets)
	}
}

func TestTearDownLeavesForeignMachines(t *testing.T) {
	e, h, _, env := setup(t)
	c, w, _ := e.Create(context.Background(), Request{Environment: env.ID, Name: "x", Hours: 1})
	mustRun(t, w)
	id := "c" + webID[1:]
	h.nics[id][0].Key = "network:default" // somebody took it over
	_, w, err := e.Delete(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := w(context.Background(), func(string) {}); err == nil {
		t.Error("deleted without a word")
	}
	if slices.Contains(h.calls, "delete "+id) {
		t.Error("a machine on a foreign network was deleted")
	}
	if c, _ = e.Store.Copy(c.ID); c.State != Stuck {
		t.Errorf("state %s", c.State)
	}
}

func TestProjectDoesNotCopyCopies(t *testing.T) {
	all := []virt.Domain{{UUID: webID, Project: "p"}, {UUID: dbID, Project: "p"}}
	ms, err := Environment{Project: "p"}.Resolve(all, func(id string) bool { return id == dbID })
	if err != nil || len(ms) != 1 {
		t.Errorf("%v %v", ms, err)
	}
}

func TestRestartAdoptsLeftovers(t *testing.T) {
	e, h, sp, env := setup(t)
	c, w, _ := e.Create(context.Background(), Request{Environment: env.ID, Name: "live", Hours: 1})
	mustRun(t, w)
	e2 := New(e.Store, h, &fakeSpaces{}, nil)
	_, _ = e.Store.updateCopy(c.ID, func(c *Copy) { c.State = Creating; c.Machines[0].UUID = "" })
	e2.recover()
	e2.tick(context.Background(), func(_ string, w Work) { mustRun(t, w) })
	if len(h.doms) != 2 || len(h.nets) != 0 {
		t.Errorf("left %v %v", h.doms, h.nets)
	}
	_ = sp
}

func sign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestWebhook(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	body := `{"ref":"refs/heads/feature/x","after":"` + sha + `","repository":{"full_name":"me/shop"}}`
	h := http.Header{}
	h.Set("X-GitHub-Event", "push")
	h.Set("X-Hub-Signature-256", sign("s", body))
	p, ok, err := ParseHook("github", "s", h, []byte(body))
	if err != nil || !ok || p.Branch != "feature/x" || p.Commit != sha {
		t.Fatalf("%+v %v %v", p, ok, err)
	}
	if _, _, err := ParseHook("github", "s", h, []byte(body+" ")); !errors.Is(err, ErrSignature) {
		t.Error("changed body accepted")
	}
	if _, _, err := ParseHook("github", "", h, []byte(body)); !errors.Is(err, ErrSignature) {
		t.Error("no secret accepted")
	}
	if _, _, err := ParseHook("gitlab", "s", h, []byte(body)); !errors.Is(err, ErrSignature) {
		t.Error("gitlab without a token accepted")
	}
	evil := `{"ref":"refs/heads/x';reboot;'","after":"` + sha + `","repository":{"full_name":"me/shop"}}`
	h.Set("X-Hub-Signature-256", sign("s", evil))
	if _, _, err := ParseHook("github", "s", h, []byte(evil)); !errors.Is(err, ErrInvalid) {
		t.Errorf("shell characters accepted: %v", err)
	}

	e, host, _, env := setup(t)
	var ran []string
	host.exec = func(_, in string) Output { ran = append(ran, in); return Output{} }
	env.Hook = &Hook{Enabled: true, Provider: "github", Repo: "me/shop", Branches: "feature/*", Hours: 2, Machine: webID, Script: "deploy"}
	if env, err = e.Store.SaveEnvironment(env, "onur"); err != nil {
		t.Fatal(err)
	}
	c, w, _, err := e.HandlePush(context.Background(), env, p)
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, w)
	if last := ran[len(ran)-1]; !strings.Contains(last, "VIRTOMIR_BRANCH='feature/x'") || !strings.HasSuffix(last, "deploy\n") {
		t.Errorf("script %q", last)
	}
	again, _, _, err := e.HandlePush(context.Background(), env, p)
	if err != nil || again.ID != c.ID {
		t.Errorf("a second push made another copy: %v", err)
	}
	if _, w, _, _ := e.HandlePush(context.Background(), env, Push{Repo: "me/shop", Branch: "main", Commit: sha}); w != nil {
		t.Error("a branch outside the pattern got a copy")
	}
	if _, _, _, err := e.HandlePush(context.Background(), env, Push{Repo: "other/shop", Branch: "feature/x"}); err == nil {
		t.Error("another repository was accepted")
	}
	p.Deleted = true
	_, w, _, err = e.HandlePush(context.Background(), env, p)
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, w)
	if len(host.doms) != 2 {
		t.Error("the deleted branch kept its copy")
	}
	if !e.Store.FirstDelivery("a") || e.Store.FirstDelivery("a") {
		t.Error("a repeated call counts twice")
	}
}

func TestTrialThenReal(t *testing.T) {
	e, h, _, _ := setup(t)
	changed := map[string]bool{}
	h.exec = func(id, in string) Output {
		switch {
		case strings.HasSuffix(in, "upgrade-it"):
			changed[id] = true
		case strings.HasPrefix(in, "PATH="):
			if changed[id] {
				return Output{Stdout: "#packages\nnginx 2\n#services\nssh.service\n#ports\ntcp 0.0.0.0:22\n"}
			}
			return Output{Stdout: "#packages\nnginx 1\n#services\nssh.service\nweb.service\n#ports\ntcp 0.0.0.0:22\ntcp 127.0.0.1:9\n"}
		case in == "fail-on-real" && id == webID && changed[id]:
			return Output{Code: 1, Stdout: "broken"}
		}
		return Output{}
	}
	tr, w, err := e.StartTrial(context.Background(), Trial{Machine: webID, Change: Change{Kind: "script", Script: "upgrade-it"}, Hours: 1,
		Checks: []Check{{Kind: "script", Script: "fail-on-real", TimeoutSec: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.ApplyTrial(tr.ID, "onur", true); !errors.Is(err, ErrRefused) {
		t.Errorf("applied before it passed: %v", err)
	}
	mustRun(t, w)
	tr, _ = e.Store.Trial(tr.ID)
	if tr.State != TrialPassed || changed[webID] {
		t.Fatalf("state %s %s, real one changed: %v", tr.State, tr.Message, changed[webID])
	}
	if d := tr.Tried.Diff; len(d) != 2 || d[0].Name != "web.service" || !d[0].Bad || d[1].After != "2" {
		t.Errorf("diff %+v", d)
	}
	h.calls = nil
	_, w, err = e.ApplyTrial(tr.ID, "onur", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := w(context.Background(), func(string) {}); err == nil {
		t.Error("a failing check was not reported")
	}
	tr, _ = e.Store.Trial(tr.ID)
	if want := []string{"snapshot", "revert before-trial-" + tr.ID}; tr.State != TrialReverted || !slices.Equal(h.calls, want) {
		t.Errorf("state %s, calls %v", tr.State, h.calls)
	}
}

func TestDnsmasqConf(t *testing.T) {
	sp := Space{ID: "0011aabb", Segments: []Segment{{Gateway: "10.1.0.1/24", Start: "10.1.0.50", End: "10.1.0.99", Domain: "lab"}, {Gateway: "10.2.0.1/24"}},
		Hosts: [][]Host{{{MAC: "52:54:00:00:00:01", Address: "10.1.0.5", Name: "web"}, {MAC: "52:54:00:00:00:02", Address: "10.1.0.6", Name: "x\ndhcp-script=/bin/sh"}, {MAC: "52:54:00:00:00:03", Address: "10.9.0.6", Name: "far"}}}}
	conf, err := dnsmasqConf(sp, filepath.Join(t.TempDir(), "l"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conf, "dhcp-host=52:54:00:00:00:01,10.1.0.5,web\n") || strings.Contains(conf, "dhcp-script") || strings.Contains(conf, "10.9.0.6") {
		t.Error(conf)
	}
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq to ask")
	}
	f := filepath.Join(t.TempDir(), "c")
	_ = os.WriteFile(f, []byte(conf), 0o600)
	if out, err := exec.Command(bin, "--test", "--conf-file="+f).CombinedOutput(); err != nil {
		t.Errorf("dnsmasq: %s", out)
	}
}

func TestForwardReachesTheCopy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "inside") }))
	defer srv.Close()
	f := forwards{spaces: &fakeSpaces{dial: strings.TrimPrefix(srv.URL, "http://")}}
	fw, err := f.add("0011aabb", Forward{ForwardRequest: ForwardRequest{Port: 80, Local: true}, Address: "10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort("127.0.0.1", itoa(fw.HostPort))
	res, err := http.Get("http://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(b) != "inside" {
		t.Errorf("%q", b)
	}
	f.drop("0011aabb", fw.HostPort)
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		t.Error("still open")
	}
}

func itoa(n int) string {
	return strings.TrimPrefix(netip.AddrPortFrom(netip.IPv4Unspecified(), uint16(n)).String(), "0.0.0.0:")
}

func TestWayOutIsPublicOnly(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "64:ff9b::a00:1", "224.0.0.1", "0.0.0.0"} {
		if public(netip.MustParseAddr(a)) {
			t.Errorf("%s counts as public", a)
		}
	}
	if !public(netip.MustParseAddr("1.1.1.1")) {
		t.Error("1.1.1.1 is public")
	}
	if c, err := publicDial(context.Background(), "tcp", "127.0.0.1:80"); err == nil {
		c.Close()
		t.Error("reached this host")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodConnect, "http://x", nil)
	req.Host = "example.com:22"
	newProxy(publicDial).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("CONNECT to port 22: %d", rec.Code)
	}
}

func TestDefaultGateway(t *testing.T) {
	r := "Iface\tDestination\tGateway\nbr0\t00000000\t0101A8C0\t0003\n"
	if a := defaultGateway(r, "br0"); a.String() != "192.168.1.1" {
		t.Error(a)
	}
}
