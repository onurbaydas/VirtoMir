package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// fakeHost is two hosts with machines, behind the requests the engine makes.
type fakeHost struct {
	mu       sync.Mutex
	hosts    map[string]map[string]*machine // host, UUID
	networks map[string][]virt.VNetwork
	down     map[string]bool
	refuse   map[string]error // by "METHOD suffix"
	calls    []string
	notices  []string
	n        int
}

type machine struct {
	d     virt.Domain
	set   virt.Settings
	disk  uint64
	plans []schedule.Schedule
	fw    virt.Firewall
}

func newFake() *fakeHost {
	return &fakeHost{hosts: map[string]map[string]*machine{"a": {}, "b": {}}, networks: map[string][]virt.VNetwork{"a": {{Name: "default", Mode: "nat", Subnet: "192.168.122.1/24"}}},
		down: map[string]bool{}, refuse: map[string]error{}}
}

func (f *fakeHost) add(host, name string, on bool) string {
	f.n++
	id := fmt.Sprintf("u-%d", f.n)
	st := virt.StateShutoff
	if on {
		st = virt.StateRunning
	}
	f.hosts[host][id] = &machine{d: virt.Domain{UUID: id, Name: name, State: st}, disk: 20 << 30, set: virt.Settings{VCPUs: 2, MaxVCPUs: 2, Sockets: 1, Cores: 2, Threads: 1, MemoryMiB: 2048, CurrentMemoryMiB: 2048}}
	return id
}

func (f *fakeHost) Members() (string, []Member) { return "a", []Member{{"a", "alpha"}, {"b", "beta"}} }
func (f *fakeHost) Notice(s, t string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, t)
}

func (f *fakeHost) Call(_ context.Context, by, host, method, path string, in, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down[host] {
		return errors.New("no route")
	}
	path, query, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1"), "?")
	if method != http.MethodGet {
		f.calls = append(f.calls, by+" "+host+" "+method+" "+path)
		for k, err := range f.refuse {
			if m, suffix, _ := strings.Cut(k, " "); m == method && strings.HasSuffix(path, suffix) {
				return err
			}
		}
	}
	give := func(v any) error {
		raw, _ := json.Marshal(v)
		if out == nil {
			return nil
		}
		return json.Unmarshal(raw, out)
	}
	take := func(v any) { raw, _ := json.Marshal(in); _ = json.Unmarshal(raw, v) }
	all := f.hosts[host]
	part := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case method == "GET" && path == "/domains":
		var ds []virt.Domain
		for _, k := range slices.Sorted(maps.Keys(all)) {
			ds = append(ds, all[k].d)
		}
		return give(map[string]any{"domains": ds})
	case method == "GET" && path == "/networks":
		return give(map[string]any{"networks": f.networks[host]})
	case method == "POST" && path == "/networks":
		var n virt.NetworkSpec
		take(&n)
		f.networks[host] = append(f.networks[host], virt.VNetwork{Name: n.Name, Mode: n.Mode, Subnet: n.Subnet})
		return nil
	case method == "POST" && path == "/domains":
		var s virt.CreateSpec
		take(&s)
		if s.Start {
			return errors.New("started before its firewall")
		}
		id := f.add(host, s.Name, false)
		m := f.hosts[host][id]
		m.set.VCPUs, m.set.MaxVCPUs, m.set.Cores, m.set.MemoryMiB, m.disk = uint(s.VCPUs), uint(s.VCPUs), s.VCPUs, s.MemoryMiB, s.DiskGiB<<30
		return give(map[string]string{"id": id, "state": "running"})
	case part[0] == "jobs":
		return give(map[string]string{"id": part[1], "state": "succeeded", "result": part[1]})
	case method == "GET" && part[0] == "schedules":
		return give(map[string]any{"schedules": all[strings.TrimPrefix(query, "domain=")].plans})
	case part[0] == "schedules":
		var s schedule.Schedule
		take(&s)
		s.ID = "s1"
		all[s.Domain].plans = []schedule.Schedule{s}
		return nil
	}
	m := all[part[1]]
	if m == nil {
		return errors.New("no such machine")
	}
	switch strings.Join(part[2:], "/") {
	case "":
		return give(struct {
			virt.Domain
			Devices []virt.Device `json:"devices"`
		}{m.d, []virt.Device{{Kind: "cdrom", Target: "sda"}, {Kind: "disk", Target: "vda", CapacityBytes: m.disk}}})
	case "settings":
		if method == "PUT" {
			take(&m.set)
		}
		return give(m.set)
	case "firewall":
		if method == "PUT" {
			take(&m.fw)
		}
		return give(m.fw)
	case "autostart":
		var b struct{ Enabled bool }
		take(&b)
		m.d.Autostart = b.Enabled
	case "disks/vda/resize":
		var b struct{ SizeGiB uint64 }
		take(&b)
		m.disk = b.SizeGiB << 30
	case "actions/start":
		m.d.State = virt.StateRunning
	case "actions/shutdown":
		m.d.State = virt.StateShutoff
	default:
		return fmt.Errorf("unexpected %s %s", method, path)
	}
	return nil
}

type fakeGit struct {
	commit string
	files  Files
	err    error
	reads  int
}

func (g *fakeGit) Head(context.Context, Repo) (string, error) { return g.commit, g.err }
func (g *fakeGit) Read(context.Context, Repo) (string, string, Files, error) {
	g.reads++
	return g.commit, "a change", g.files, g.err
}

const web = `kind: Network
name: lab
subnet: 10.20.0.0/24
---
kind: Machine
name: web-1
image: debian-13
vcpus: 2
memoryMiB: 2048
diskGiB: 20
network: lab
autostart: true
cloudInit: {sshKeys: [ssh-ed25519 AAAA me]}
backup: {at: "03:00", keep: 5}
firewall:
  rules: [{ports: 22}, {ports: "80-81", remote: 10.1.2.3/8}]
`

func setup(t *testing.T, mode Mode) (*Engine, *fakeHost, *fakeGit, string) {
	t.Helper()
	f, g := newFake(), &fakeGit{commit: "c1", files: Files{"web.yaml": []byte(web)}}
	e, err := Open(t.TempDir(), f, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	e.Git, e.JobPoll = g, time.Millisecond
	v, err := e.Save(Source{URL: "https://example.com/me/machines.git", Mode: mode}, nil)
	if err != nil || v.Name != "machines" || v.Branch != "main" {
		t.Fatalf("%+v %v", v, err)
	}
	return e, f, g, v.ID
}

func actions(p *Plan) string {
	var out []string
	for _, s := range p.Steps {
		out = append(out, s.Name+"="+string(s.Action))
	}
	return strings.Join(out, " ")
}

func check(t *testing.T, e *Engine, id, want string) Plan {
	t.Helper()
	v, err := e.Check(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(v.Plan); got != want {
		t.Fatalf("got %s, want %s: %+v", got, want, v.Plan)
	}
	return *v.Plan
}

func TestMakeThenNothingToDo(t *testing.T) {
	e, f, g, id := setup(t, Show)
	p := check(t, e, id, "lab=create web-1=create")
	run, err := e.Apply(t.Context(), id, Request{Plan: p.ID}, "onur", func(string) {})
	if err != nil || !run.OK {
		t.Fatalf("%+v %v", run, err)
	}
	// The start comes last, after the firewall.
	want := []string{"onur a POST /networks", "onur a POST /domains", "onur a PUT /domains/u-1/firewall", "onur a PUT /schedules", "onur a PUT /domains/u-1/autostart", "onur a POST /domains/u-1/actions/start"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("%q", f.calls)
	}
	check(t, e, id, "lab=same web-1=same")
	if g.reads != 1 {
		t.Fatalf("read %d times for one commit", g.reads)
	}
	// Somebody switched it off: without "running" in the file that is their business.
	f.hosts["a"]["u-1"].d.State = virt.StateShutoff
	check(t, e, id, "lab=same web-1=same")
}

func TestChange(t *testing.T) {
	e, f, g, id := setup(t, Show)
	p := check(t, e, id, "lab=create web-1=create")
	if _, err := e.Apply(t.Context(), id, Request{Plan: p.ID}, "onur", func(string) {}); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	text := strings.NewReplacer("vcpus: 2", "vcpus: 6\ndescription: The shop\nrunning: false", "diskGiB: 20", "diskGiB: 40", "ports: 22", "ports: 2222", "debian-13", "debian-12").Replace(web)
	g.commit, g.files = "c2", Files{"web.yaml": []byte(text)}
	old := p
	p = check(t, e, id, "lab=same web-1=change")
	if _, err := e.Apply(t.Context(), id, Request{Plan: old.ID}, "onur", func(string) {}); err == nil || len(f.calls) > 0 {
		t.Fatalf("an old plan was applied: %v %q", err, f.calls)
	}
	var fields []string
	for _, d := range p.Steps[1].Changes {
		fields = append(fields, d.Field)
	}
	if got := strings.Join(fields, " "); got != "vcpus description diskGiB firewall running" || !strings.Contains(strings.Join(p.Steps[1].Notes, " "), "count only when a machine is made") {
		t.Fatalf("%s %q", got, p.Steps[1].Notes)
	}
	if run, err := e.Apply(t.Context(), id, Request{Plan: p.ID}, "onur", func(string) {}); err != nil || !run.OK {
		t.Fatalf("%+v %v", run, err)
	}
	m := f.hosts["a"]["u-1"]
	if m.set.VCPUs != 6 || m.set.MaxVCPUs != 6 || m.set.Sockets*m.set.Cores*m.set.Threads != 6 || m.set.Description != "The shop" || m.disk != 40<<30 || m.d.State != virt.StateShutoff || m.fw.Rules[0].Ports != "2222" {
		t.Fatalf("%+v", m)
	}
	check(t, e, id, "lab=same web-1=same")
	// A smaller disk is said, never done.
	g.commit, g.files = "c3", Files{"web.yaml": []byte(strings.Replace(text, "diskGiB: 40", "diskGiB: 10", 1))}
	p = check(t, e, id, "lab=same web-1=same")
	if !strings.Contains(strings.Join(p.Steps[1].Notes, " "), "not made smaller") {
		t.Fatalf("%q", p.Steps[1].Notes)
	}
}

func TestMachinesItDidNotMake(t *testing.T) {
	e, f, g, id := setup(t, Auto)
	f.networks["a"] = append(f.networks["a"], virt.VNetwork{Name: "lab", Mode: "nat", Subnet: "10.20.0.1/24"})
	uuid := f.add("b", "web-1", true) // on the other host
	p := check(t, e, id, "lab=same web-1=adopt")
	e.tick(t.Context(), id)
	if len(f.calls) > 0 {
		t.Fatalf("touched: %q", f.calls)
	}
	run, err := e.Apply(t.Context(), id, Request{Plan: p.ID, Confirm: []string{"Machine web-1"}}, "onur", func(string) {})
	if err != nil || !run.OK || !f.hosts["b"][uuid].d.Autostart {
		t.Fatalf("%+v %v", run, err)
	}
	check(t, e, id, "lab=same web-1=same")

	// Its host is away: nobody may make a second one.
	f.down["b"] = true
	check(t, e, id, "lab=same web-1=blocked")
	f.down["b"] = false
	// It moved: still the same machine.
	f.hosts["a"][uuid] = f.hosts["b"][uuid]
	delete(f.hosts["b"], uuid)
	check(t, e, id, "lab=same web-1=same")

	// Deleted by somebody: it does not come back by itself.
	delete(f.hosts["a"], uuid)
	f.calls = nil
	e.tick(t.Context(), id)
	check(t, e, id, "lab=same web-1=gone")
	if len(f.calls) > 0 {
		t.Fatalf("made again: %q", f.calls)
	}

	// Its description left the repository.
	g.commit, g.files = "c2", Files{"web.yaml": []byte("kind: Network\nname: lab\nsubnet: 10.20.0.0/24\n")}
	p = check(t, e, id, "lab=same web-1=left")
	if _, err = e.Apply(t.Context(), id, Request{Plan: p.ID, Confirm: []string{"Machine web-1"}}, "onur", func(string) {}); err != nil {
		t.Fatal(err)
	}
	check(t, e, id, "lab=same")
}

func TestMistakesStopEverything(t *testing.T) {
	e, f, g, id := setup(t, Auto)
	g.files = Files{"a.yaml": []byte("kind: Network\nname: lab\nsubnet: 10.20.0.0/24\n"), "b.yaml": []byte("kind: Machine\nname: x\nmemory: 5\n")}
	e.tick(t.Context(), id)
	e.tick(t.Context(), id)
	v, _ := e.View(id)
	if len(f.calls) > 0 || len(v.Plan.Problems) != 1 || !strings.HasPrefix(v.Plan.Problems[0], `b.yaml:3: the field "memory"`) || len(f.notices) != 1 {
		t.Fatalf("%q %+v %q", f.calls, v.Plan, f.notices)
	}
	if _, err := e.Apply(t.Context(), id, Request{Plan: v.Plan.ID}, "onur", func(string) {}); err == nil {
		t.Fatal("applied with mistakes")
	}
	g.commit, g.files = "c2", Files{}
	check(t, e, id, "")
	if v, _ = e.View(id); len(v.Plan.Problems) != 1 {
		t.Fatalf("an empty repository: %+v", v.Plan)
	}
}

func TestAutoWaitsAfterAFailure(t *testing.T) {
	e, f, _, id := setup(t, Auto)
	now := time.Now()
	e.Now = func() time.Time { return now }
	f.refuse["PUT /firewall"] = errors.New("needs approval")
	e.tick(t.Context(), id)
	if m := f.hosts["a"]["u-1"]; m == nil || m.d.State != virt.StateShutoff {
		t.Fatalf("it runs without its firewall: %+v", m)
	}
	n := len(f.calls)
	e.tick(t.Context(), id) // the rest differs now: tried at once, then waited
	e.tick(t.Context(), id)
	tried := len(f.calls)
	e.tick(t.Context(), id)
	if tried == n || len(f.calls) != tried {
		t.Fatalf("%d %d %d", n, tried, len(f.calls))
	}
	now = now.Add(2 * time.Hour)
	delete(f.refuse, "PUT /firewall")
	e.tick(t.Context(), id)
	if f.hosts["a"]["u-1"].d.State != virt.StateRunning {
		t.Fatal("it never got its first start")
	}
	f.hosts["a"]["u-1"].d.State = virt.StateShutoff // from here on it is up to its users
	check(t, e, id, "lab=same web-1=same")
}

func TestShowTellsOnce(t *testing.T) {
	e, f, _, id := setup(t, Show)
	e.tick(t.Context(), id)
	e.tick(t.Context(), id)
	if len(f.calls) > 0 || len(f.notices) != 1 {
		t.Fatalf("%q %q", f.calls, f.notices)
	}
}

func TestTwoRepositories(t *testing.T) {
	e, _, _, id := setup(t, Show)
	p := check(t, e, id, "lab=create web-1=create")
	if _, err := e.Apply(t.Context(), id, Request{Plan: p.ID}, "onur", func(string) {}); err != nil {
		t.Fatal(err)
	}
	v, err := e.Save(Source{URL: "https://example.com/other.git"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(t, e, v.ID, "lab=same web-1=blocked")
}

func TestFiles(t *testing.T) {
	e, f, _, _ := setup(t, Show)
	f.add("a", "web-1", false)
	files := Files{"x": []byte(web)}
	p, err := e.PlanFiles(t.Context(), files)
	if err != nil || actions(&p) != "lab=create web-1=change" {
		t.Fatalf("%+v %v", p, err)
	}
	if run, err := e.ApplyFiles(t.Context(), files, Request{Plan: p.ID}, "onur", func(string) {}); err != nil || !run.OK {
		t.Fatalf("%+v %v", run, err)
	}
	if p, _ = e.PlanFiles(t.Context(), files); p.Todo() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestSecretsStayOut(t *testing.T) {
	e, _, _, id := setup(t, Show)
	token := "tok-12345"
	v, _ := e.View(id)
	if _, err := e.Save(v.Source, &token); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(e.path)
	box, _ := os.ReadFile(filepath.Join(filepath.Dir(e.path), "gitops.sealed"))
	if strings.Contains(string(raw)+string(box), token) {
		t.Fatal("the token can be read in the state folder")
	}
	moved := v.Source
	moved.URL = "https://elsewhere.example.com/x.git"
	if _, err := e.Save(moved, nil); err == nil {
		t.Fatal("the token would go to another address")
	}
	back, err := Open(filepath.Dir(e.path), newFake(), slog.New(slog.DiscardHandler))
	if err != nil || len(back.List()) != 1 || !back.List()[0].HasToken {
		t.Fatalf("%+v %v", back.List(), err)
	}
	if err := back.Remove(id); err != nil || len(back.secrets) != 0 {
		t.Fatal(err)
	}
}

func TestRepoCheck(t *testing.T) {
	for _, r := range []Repo{
		{URL: "file:///etc", Branch: "main"}, {URL: "ext::sh -c id", Branch: "main"}, {URL: "--upload-pack=x", Branch: "main"}, {URL: "git@github.com:a/b", Branch: "main"},
		{URL: "https://u:p@example.com/a", Branch: "main"}, {URL: "http://example.com/a", Branch: "main", Token: "x"}, {URL: "https://example.com/a", Branch: "-x"},
		{URL: "https://example.com/a", Branch: "a..b"}, {URL: "https://example.com/a", Branch: "main", Folder: "../x"}, {URL: "https://example.com/a", Branch: "main", Folder: "/x"},
		{URL: "https://example.com/a", Branch: "main", Token: "x\ny"},
	} {
		if r.check() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	if err := (Repo{URL: "https://example.com/a/b.git", Branch: "feature/x", Folder: "hosts/a", Token: "t"}).check(); err != nil {
		t.Error(err)
	}
}

func TestParse(t *testing.T) {
	for text, want := range map[string]string{
		"kind: Pod\nname: x":                  "a.yaml:1: kind \"Pod\" is not known",
		"- a":                                 "expected \"kind",
		"kind: Machine\nname: ../x":           "name:",
		"kind: Machine\nname: x\nvcpus: many": "cannot unmarshal",
		"kind: Machine\nname: x\nimage: a/b":  "no full path",
		"kind: Machine\nname: x\nimage: d\ncloudInit:\n  user: a\n  password: geheim": "a.yaml:6: passwords do not belong in Git",
		"kind: Machine\nname: x\nbackup: {every: sometimes}":                          "backup:",
		"kind: Machine\nname: x\nfirewall: {rules: [{ports: 99999}]}":                 "firewall:",
		"kind: Machine\nname: x\n---\nkind: Machine\nname: x":                         "already described at a.yaml:1",
		"kind: Network\nname: x\nmode: nat":                                           "subnet is needed",
		"a: [":                                                                        "a.yaml:",
	} {
		_, problems := Parse(Files{"a.yaml": []byte(text)})
		if len(problems) != 1 || !strings.Contains(problems[0], want) {
			t.Errorf("%q: %q, want %q", text, problems, want)
		}
	}
	if objs, problems := Parse(Files{"a.yaml": []byte("# only a comment\n---\n" + web)}); len(objs) != 2 || len(problems) > 0 {
		t.Errorf("%+v %q", objs, problems)
	}
}

// What is exported describes exactly what is there.
func TestExport(t *testing.T) {
	e, f, _, id := setup(t, Show)
	p := check(t, e, id, "lab=create web-1=create")
	if _, err := e.Apply(t.Context(), id, Request{Plan: p.ID}, "onur", func(string) {}); err != nil {
		t.Fatal(err)
	}
	f.hosts["a"]["u-1"].set.Description = "yes: 'really'\nsecond line"
	f.add("b", "db", true)
	text, err := e.Export(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p, err = e.PlanFiles(t.Context(), Files{"machines.yaml": text})
	if err != nil || len(p.Problems) > 0 || p.Todo() != 0 || len(p.Steps) != 3 {
		t.Fatalf("%+v %v\n%s", p, err, text)
	}
}
