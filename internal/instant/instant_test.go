package instant

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/dr"
	"github.com/onurbaydas/virtomir/internal/virt"
)

type fakeHost struct {
	backups  []virt.Backup
	holds    map[string]string // backup/key → what
	machines map[string]virt.InstantState
	specs    []virt.InstantSpec
	nets     map[string]bool
	startErr error
	moveErr  error
	moves    int
	exec     func(argv []string) (virt.GuestExecResult, error)
	noAgent  bool
	original bool
}

func newFake() *fakeHost {
	return &fakeHost{holds: map[string]string{}, machines: map[string]virt.InstantState{}, nets: map[string]bool{},
		exec: func([]string) (virt.GuestExecResult, error) { return virt.GuestExecResult{}, nil }}
}

func (f *fakeHost) ListBackups(_ virt.BackupDir, uuid string) ([]virt.Backup, error) {
	return slices.DeleteFunc(slices.Clone(f.backups), func(b virt.Backup) bool { return uuid != "" && b.DomainUUID != uuid }), nil
}
func (f *fakeHost) BackupChain(_ context.Context, _ virt.BackupDir, id string) (virt.Backup, [][]string, error) {
	return virt.Backup{ID: id, Disks: []virt.BackupDisk{{Target: "vda"}}}, [][]string{{id}}, nil
}
func (f *fakeHost) HoldBackup(_ virt.BackupDir, id, key, what string) error {
	f.holds[id+"/"+key] = what
	return nil
}
func (f *fakeHost) ReleaseBackup(_ virt.BackupDir, id, key string) error {
	delete(f.holds, id+"/"+key)
	return nil
}
func (f *fakeHost) PlanInstant(_ context.Context, dir virt.BackupDir, s virt.InstantSpec) (virt.InstantMachine, error) {
	f.specs = append(f.specs, s)
	return virt.InstantMachine{UUID: "u-" + s.Name, Name: s.Name, Backup: s.Backup, Dir: string(dir)}, nil
}
func (f *fakeHost) StartInstant(_ context.Context, m virt.InstantMachine, _ func(string)) error {
	if len(f.holds) == 0 {
		return errors.New("started before the backup was protected")
	}
	if f.startErr == nil {
		f.machines[m.UUID] = virt.InstantState{Running: true, Agent: !f.noAgent, Channel: !f.noAgent, Reads: true}
	}
	return f.startErr
}
func (f *fakeHost) InstantState(m virt.InstantMachine) (virt.InstantState, error) {
	st, ok := f.machines[m.UUID]
	st.Gone = !ok
	return st, nil
}
func (f *fakeHost) MoveInstant(ctx context.Context, m virt.InstantMachine, _ uint64, _ func(string)) error {
	f.moves++
	return errors.Join(ctx.Err(), f.moveErr)
}
func (f *fakeHost) DiscardInstant(m virt.InstantMachine) error {
	delete(f.machines, m.UUID)
	return nil
}
func (f *fakeHost) CloseBackup(virt.InstantMachine, bool) bool { return true }
func (f *fakeHost) InstantNetworks(virt.BackupDir, string) ([]string, error) {
	return []string{"bridge:br0"}, nil
}
func (f *fakeHost) CreateIsolatedNetwork(n string) error { f.nets[n] = true; return nil }
func (f *fakeHost) DropIsolatedNetwork(n string) error   { delete(f.nets, n); return nil }
func (f *fakeHost) Screenshot(string) ([]byte, error)    { return []byte("\x89PNG"), nil }
func (f *fakeHost) AgentAnswers(string) bool             { return f.original }
func (f *fakeHost) GuestInfo(string) (virt.GuestInfo, error) {
	return virt.GuestInfo{OS: "Debian GNU/Linux 13 (trixie)"}, nil
}
func (f *fakeHost) GuestExec(_ context.Context, _ string, argv []string) (virt.GuestExecResult, error) {
	return f.exec(argv)
}

func open(t *testing.T, f *fakeHost, dir string) *Service {
	t.Helper()
	s, err := Open(Options{Dir: dir, Host: f, BackupDir: func() string { return "/b" },
		Start: func(_, _ string, fn func(context.Context, func(string)) (string, error)) {
			_, _ = fn(context.Background(), func(string) {})
		}})
	if err != nil {
		t.Fatal(err)
	}
	s.every = 0
	return s
}

var quiet = func(string) {}

func TestStartMoveDiscard(t *testing.T) {
	f, ctx := newFake(), context.Background()
	s := open(t, f, t.TempDir())
	x, err := s.Start(ctx, Request{Backup: "web/1", Name: "web-now"}, "ayse", quiet)
	if err != nil {
		t.Fatal(err)
	}
	if f.specs[0].Network != virt.InstantOff || f.specs[0].Throwaway {
		t.Errorf("the default is no network: %+v", f.specs[0])
	}
	if len(f.holds) != 1 || len(s.Sessions()) != 1 || s.Sessions()[0].State != Running {
		t.Fatalf("holds %v, sessions %+v", f.holds, s.Sessions())
	}
	f.moveErr = errors.New("pool full")
	if err := s.Move(ctx, x.ID, quiet); err == nil || s.Sessions()[0].State != Running || s.Sessions()[0].Error == "" || len(f.holds) != 1 {
		t.Errorf("a failed move leaves the machine on its backup: %v %+v", err, s.Sessions()[0])
	}
	f.moveErr = nil
	if err := s.Move(ctx, x.ID, quiet); err != nil {
		t.Fatal(err)
	}
	if y := s.Sessions()[0]; y.State != Moved || y.Untouched == nil || !*y.Untouched || len(f.holds) != 0 {
		t.Errorf("after the move: %+v %v", y, f.holds)
	}
	if err := s.Discard(x.ID); err != nil || len(f.machines) != 1 {
		t.Errorf("clearing a finished line must not delete the machine: %v", err)
	}
	x, _ = s.Start(ctx, Request{Backup: "web/1", Name: "web-2"}, "ayse", quiet)
	if err := s.Discard(x.ID); err != nil || len(f.machines) != 1 || len(f.holds) != 0 || len(s.Sessions()) != 0 {
		t.Errorf("discard: %v %v %v", err, f.machines, f.holds)
	}
	f.startErr = errors.New("no")
	if _, err := s.Start(ctx, Request{Backup: "web/1", Name: "web-3"}, "", quiet); err == nil || len(f.holds) != 0 || len(s.Sessions()) != 0 {
		t.Errorf("a failed start leaves something: %v %v", f.holds, s.Sessions())
	}
	for _, r := range []Request{{Name: "x"}, {Backup: "b", Network: "bridge"}} {
		if _, err := s.Start(ctx, r, "", quiet); err == nil {
			t.Errorf("%+v was accepted", r)
		}
	}
	if err := s.Move(ctx, "nope", quiet); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestRestart(t *testing.T) {
	f, dir := newFake(), t.TempDir()
	s := open(t, f, dir)
	x, _ := s.Start(context.Background(), Request{Backup: "web/1", Name: "a"}, "", quiet)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	_ = s.Move(stopped, x.ID, quiet) // VirtoMir stops in the middle of it
	_ = s.change(func(st *state) {
		st.Sessions = append(st.Sessions, Session{ID: "half", State: Starting, Machine: virt.InstantMachine{UUID: "u-half", Backup: "web/1"}},
			Session{ID: "pr", Purpose: forProof, State: Running, Machine: virt.InstantMachine{UUID: "u-pr", Backup: "web/1"}})
		st.Networks = []string{"virtomir-proof-1-1"}
	})
	f.nets["virtomir-proof-1-1"] = true
	f.machines["u-half"], f.machines["u-pr"] = virt.InstantState{Running: true}, virt.InstantState{Running: true}

	s = open(t, f, dir)
	if s.Sessions()[0].State != Moving {
		t.Fatalf("state %+v", s.Sessions())
	}
	s.reconcile()
	if len(f.machines) != 1 || len(f.nets) != 0 || f.moves != 2 {
		t.Errorf("machines %v, nets %v, moves %d", f.machines, f.nets, f.moves)
	}
	if l := s.Sessions(); len(l) != 1 || l[0].State != Moved {
		t.Errorf("sessions %+v", l)
	}
	// Deleted behind VirtoMir's back: the backup is free again.
	x, _ = s.Start(context.Background(), Request{Backup: "web/1", Name: "b"}, "", quiet)
	delete(f.machines, x.Machine.UUID)
	s.reconcile()
	if len(f.holds) != 0 {
		t.Errorf("holds %v", f.holds)
	}
}

func proofHost() *fakeHost {
	f := newFake()
	f.backups = []virt.Backup{
		{ID: "db/1", Domain: "db", DomainUUID: "db", Created: time.Unix(100, 0)},
		{ID: "db/2", Domain: "db", DomainUUID: "db", Created: time.Unix(200, 0)},
		{ID: "web/1", Domain: "web", DomainUUID: "web", Created: time.Unix(150, 0)},
	}
	return f
}

func TestProof(t *testing.T) {
	f := proofHost()
	s := open(t, f, t.TempDir())
	var heard []string
	s.o.OnProof = func(_, name string, err error) { heard = append(heard, name+": "+errText(err)) }
	s.o.Recovery = func() []dr.RecoveryPlan {
		return []dr.RecoveryPlan{{ID: "r1", Name: "shop", BootGroups: []dr.BootGroup{
			{Order: 2, VMs: []dr.PlanVM{{VMUUID: "web", SourceName: "web"}}}, {Order: 1, VMs: []dr.PlanVM{{VMUUID: "db", SourceName: "db"}}}}}}
	}
	p, err := s.PutPlan(Plan{Name: "Shop", Every: "monthly", Day: 1, At: "03:00", Recovery: "r1", CheckMinutes: 1,
		Machines: []Machine{{UUID: "db", Checks: []Check{{Kind: "service", Name: "postgresql"}, {Kind: "port", Port: 5432}}}}})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.RunPlan(context.Background(), p.ID, "ayse", quiet)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.Proof(id)
	if r.Result != Passed || len(r.Machines) != 2 || r.Machines[0].Backup != "db/2" || r.Machines[1].Name != "web" || !r.Machines[0].Screen || len(r.Machines[0].Checks) != 2 {
		t.Errorf("%+v", r)
	}
	for _, sp := range f.specs {
		if !sp.Throwaway || sp.Network != virt.InstantIsolated || !strings.HasPrefix(sp.Networks["bridge:br0"], virt.IsolatedPrefix) {
			t.Errorf("not isolated: %+v", sp)
		}
	}
	if len(f.machines)+len(f.nets)+len(f.holds)+len(s.st.Sessions)+len(s.st.Networks) != 0 {
		t.Errorf("something stays: %v %v %v", f.machines, f.nets, f.holds)
	}
	var page bytes.Buffer
	if err := s.WriteReport(&page, id); err != nil || !strings.Contains(page.String(), "port 5432") || !strings.Contains(page.String(), "data:image/png") {
		t.Errorf("report: %v %s", err, page.String())
	}
	if len(heard) != 2 || heard[0] != "db: " {
		t.Errorf("heard %q", heard)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestProofResults(t *testing.T) {
	run := func(change func(*fakeHost), uuid string) (Proof, error) {
		t.Helper()
		f := proofHost()
		change(f)
		s := open(t, f, t.TempDir())
		step := time.Unix(0, 0)
		s.now = func() time.Time { step = step.Add(20 * time.Second); return step }
		p, err := s.PutPlan(Plan{Name: "p", Every: "weekly", At: "03:00", Machines: []Machine{{UUID: uuid, Name: uuid, Checks: []Check{{Kind: "http", Port: 80, Text: "Welcome"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.RunPlan(context.Background(), p.ID, "", quiet)
		if len(f.machines)+len(f.nets) != 0 {
			t.Error("something stays")
		}
		return s.Proofs()[0], err
	}
	answer := func(r virt.GuestExecResult, err error) func(*fakeHost) {
		return func(f *fakeHost) { f.exec = func([]string) (virt.GuestExecResult, error) { return r, err } }
	}
	for name, c := range map[string]struct {
		change func(*fakeHost)
		uuid   string
		want   string
	}{
		"good page":      {answer(virt.GuestExecResult{Stdout: "<h1>Welcome</h1>\n200"}, nil), "web", Passed},
		"wrong page":     {answer(virt.GuestExecResult{Stdout: "It works\n200"}, nil), "web", Failed},
		"error page":     {answer(virt.GuestExecResult{Stdout: "Welcome\n503"}, nil), "web", Failed},
		"forbidden":      {answer(virt.GuestExecResult{}, errors.New("The guest agent of web does not allow this: …")), "web", Unclear},
		"no curl":        {answer(virt.GuestExecResult{ExitCode: 77, Stdout: "neither curl nor wget"}, nil), "web", Unclear},
		"no agent":       {func(f *fakeHost) { f.noAgent = true }, "web", Unclear},
		"does not start": {func(f *fakeHost) { f.startErr = errors.New("no") }, "web", Failed},
		"no backup":      {func(*fakeHost) {}, "mail", Failed},
	} {
		r, err := run(c.change, c.uuid)
		if r.Result != c.want || (err != nil) != (c.want == Failed) || r.Machines[0].Reason == "" {
			t.Errorf("%s: %s (%s), %v", name, r.Result, r.Machines[0].Reason, err)
		}
	}
}

func TestSchedule(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, time.UTC); return v }
	m := Plan{Every: "monthly", Day: 5, At: "03:00", Enabled: true}
	for now, want := range map[string]string{"2027-01-04 10:00": "2027-01-05 03:00", "2027-01-05 03:00": "2027-02-05 03:00", "2026-12-31 23:00": "2027-01-05 03:00"} {
		if got := m.next(at(now)); !got.Equal(at(want)) {
			t.Errorf("after %s: %s", now, got)
		}
	}
	w := Plan{Every: "weekly", Weekday: 0, At: "03:00"}
	if got := w.next(at("2027-01-01 10:00")); got.Weekday() != time.Sunday || !got.Equal(at("2027-01-03 03:00")) {
		t.Error(got)
	}
	f := proofHost()
	s := open(t, f, t.TempDir())
	now := at("2027-01-04 10:00")
	s.now = func() time.Time { return now }
	m.Name, m.Machines = "m", []Machine{{UUID: "web"}}
	if _, err := s.PutPlan(m); err != nil {
		t.Fatal(err)
	}
	s.startDue()
	if len(s.Proofs()) != 0 {
		t.Error("ran before its time")
	}
	now = at("2027-02-20 10:00") // off for weeks: once, not twice
	s.startDue()
	s.startDue()
	if len(s.Proofs()) != 1 {
		t.Errorf("%d runs", len(s.Proofs()))
	}
}

func TestChecksRefuse(t *testing.T) {
	for _, c := range []Check{{}, {Kind: "service", Name: "a b"}, {Kind: "service", Name: "x';rm"}, {Kind: "service", Name: "-x"}, {Kind: "port"}, {Kind: "port", Port: 70000},
		{Kind: "http", Port: 80, Path: "/$(id)"}, {Kind: "http", Port: 80, Path: "x"}, {Kind: "http", Port: 80, Path: "/'"}, {Kind: "shell"}} {
		if c.check() == nil {
			t.Errorf("%+v was accepted", c)
		}
	}
	p := Plan{Name: "x", Every: "monthly", Day: 31, At: "03:00", Machines: []Machine{{UUID: "a"}}}
	if p.check() == nil {
		t.Error("day 31 does not come every month")
	}
}

// The commands themselves, run here as the guest would.
func TestCheckCommands(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("needs Linux")
	}
	run := func(c Check) CheckResult {
		argv := c.argv(false)
		var out bytes.Buffer
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdout = &out
		_ = cmd.Run()
		return c.judge(virt.GuestExecResult{ExitCode: cmd.ProcessState.ExitCode(), Stdout: out.String()})
	}
	port, stop := listen(t)
	if r := run(Check{Kind: "port", Port: port}); !r.OK {
		t.Errorf("port: %+v", r)
	}
	if _, err := exec.LookPath("curl"); err == nil {
		if r := run(Check{Kind: "http", Port: port, Path: "/health", Text: "all good"}); !r.OK {
			t.Errorf("http: %+v", r)
		}
		if r := run(Check{Kind: "http", Port: port, Path: "/nothing"}); r.OK {
			t.Errorf("http: %+v", r)
		}
	}
	stop()
	if r := run(Check{Kind: "port", Port: port}); r.OK {
		t.Error("a closed port counts as open")
	}
}

func TestJudge(t *testing.T) {
	past := []Measure{{Backup: "0", Verdict: First}}
	add := func(m Measure) Measure {
		m.Previous = "x"
		m = judge(past, m)
		past = append(past, m)
		return m
	}
	attack := Measure{Changed: 0.6, Noise: 0.95, Turned: 0.9, Samples: 500}
	if m := judge(past, Measure{Previous: "x", Changed: 0.6, Noise: 0.95, Turned: 0.9, Samples: 500}); m.Verdict != Learning {
		t.Errorf("without a past nothing is suspicious: %+v", m)
	}
	for i := range 6 {
		if m := add(Measure{Backup: string(rune('1' + i)), Changed: 0.02, Noise: 0.1, Turned: 0.01, Samples: 300}); m.Verdict == Suspect {
			t.Fatalf("%+v", m)
		}
	}
	for name, m := range map[string]Measure{
		"a large update":       {Changed: 0.3, Noise: 0.3, Turned: 0.05, Samples: 500},
		"a few new videos":     {Changed: 0.03, Noise: 0.95, Turned: 0, Samples: 200},
		"nearly nothing":       {Changed: 0.0001, Noise: 1, Turned: 1, Samples: 5},
		"a small rotated file": {Changed: 0.005, Noise: 0.8, Turned: 0.5, Samples: 60},
	} {
		m.Previous = "x"
		if got := judge(past, m); got.Verdict != Clean {
			t.Errorf("%s: %+v", name, got)
		}
	}
	attack.Backup = "bad"
	if m := add(attack); m.Verdict != Suspect || !strings.Contains(m.Reason, "60 %") {
		t.Errorf("%+v", m)
	}
	if m := add(Measure{Backup: "later", Changed: 0.01, Samples: 100}); m.Verdict != After {
		t.Errorf("%+v", m)
	}
	if got := lastClean(&History{Measures: past}); got != "6" {
		t.Errorf("last clean %q", got)
	}
	// A disk that is encrypted from inside is always noise: only a change of habit counts.
	var enc []Measure
	for range 6 {
		enc = append(enc, Measure{Verdict: Clean, Changed: 0.05, Noise: 1, Samples: 300})
	}
	if m := judge(enc, Measure{Previous: "x", Changed: 0.5, Noise: 1, Samples: 300}); m.Verdict != Clean {
		t.Errorf("%+v", m)
	}
}

func TestSenseHoldsTheLastCleanBackup(t *testing.T) {
	f := newFake()
	for i := range 9 {
		id := string(rune('a' + i))
		f.backups = append(f.backups, virt.Backup{ID: id, Domain: "web", DomainUUID: "web", Created: time.Unix(int64(i+1), 0)})
	}
	f.backups = append(f.backups, virt.Backup{ID: "ct", Kind: "container", DomainUUID: "ct"})
	s := open(t, f, t.TempDir())
	calls, heard := 0, ""
	s.o.OnSuspect = func(name, reason string) { heard = name + reason }
	s.measure = func(_ context.Context, _, cur backupFiles) (Measure, error) {
		calls++
		if cur.Disks["vda"] == "h" {
			return Measure{Changed: 0.7, Noise: 1, Turned: 0.9, Samples: 400}, nil
		}
		return Measure{Changed: 0.02, Noise: 0.1, Samples: 300}, nil
	}
	for range 2 {
		if err := s.SenseNew(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	x := s.Senses()
	if calls != 8 || len(x) != 1 || x[0].State != Suspect || x[0].LastClean != "g" || x[0].Measures[0].Verdict != After || heard == "" {
		t.Fatalf("calls %d, %+v", calls, x)
	}
	if f.holds["g/clean"] == "" {
		t.Errorf("retention could delete the last clean backup: %v", f.holds)
	}
	if err := s.Fine("web", "h"); err != nil {
		t.Fatal(err)
	}
	if x = s.Senses(); x[0].State != Clean || x[0].Measures[0].Verdict != Clean || len(f.holds) != 0 {
		t.Errorf("%+v %v", x, f.holds)
	}
	if err := s.Fine("web", "a"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

// TestMeasureFiles encrypts part of a disk and reads real backups, full and incremental.
func TestMeasureFiles(t *testing.T) {
	for _, n := range []string{"qemu-img", "qemu-nbd", "qemu-io"} {
		if _, err := exec.LookPath(n); err != nil {
			t.Skip(n + " is not installed")
		}
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
	}
	p := func(n string) string { return filepath.Join(dir, n) }
	const MiB = 1 << 20
	disk := make([]byte, 16*MiB)
	for i := range 12 * MiB {
		disk[i] = "The quick brown fox jumps over the lazy dog. "[(i+i/977)%45]
	}
	save := func(name string) {
		if err := os.WriteFile(p("raw"), disk, 0o600); err != nil {
			t.Fatal(err)
		}
		run("qemu-img", "convert", "-c", "-f", "raw", "-O", "qcow2", p("raw"), p(name))
	}
	save("full1")
	copy(disk[0:], bytes.Repeat([]byte("edited "), 20000))
	save("full2")
	_, _ = rand.Read(disk[2*MiB : 8*MiB])
	save("full3")
	run("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", p("full2"), p("incr"))
	if err := os.WriteFile(p("noise"), disk[2*MiB:8*MiB], 0o600); err != nil {
		t.Fatal(err)
	}
	run("qemu-io", "-f", "qcow2", "-c", "write -s "+p("noise")+" 2M 6M", p("incr"))

	of := func(n string, inc bool) backupFiles {
		return backupFiles{Incremental: inc, Disks: map[string]string{"vda": p(n)}}
	}
	ctx := context.Background()
	m, err := measureFiles(ctx, of("full1", false), of("full2", false))
	if err != nil || m.Changed < 0.005 || m.Changed > 0.05 || m.Noise != 0 {
		t.Errorf("a small edit: %+v %v", m, err)
	}
	for _, c := range []backupFiles{of("full3", false), of("incr", true)} {
		m, err := measureFiles(ctx, of("full2", false), c)
		if err != nil || m.Changed < 0.45 || m.Changed > 0.55 || m.Noise < 0.95 || m.Turned < 0.95 || m.Samples < minJudged {
			t.Errorf("half of it encrypted: %+v %v", m, err)
		}
	}
}

func TestPick(t *testing.T) {
	got := pick([]span{{0, 10 * senseBlock}, {100 * senseBlock, 10 * senseBlock}}, 4)
	if !slices.Equal(got, []int64{0, 5 * senseBlock, 100 * senseBlock, 105 * senseBlock}) {
		t.Error(got)
	}
	if got := pick([]span{{0, 3 * senseBlock}}, 100); len(got) != 3 {
		t.Error(got)
	}
	if len(pick(nil, 5)) != 0 {
		t.Error("nothing to pick")
	}
}
