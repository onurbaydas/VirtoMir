package storagepolicy

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/history"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const gib = 1 << 30

var pools = []PoolFacts{
	{Name: "fast", Tier: "nvme", Copies: 2, AvailableBytes: 500 * gib, Files: true, Active: true},
	{Name: "bulk", Tier: "hdd", Copies: 1, AvailableBytes: 900 * gib, Files: true, Active: true},
	{Name: "lvm", Tier: "ssd", Copies: 2, AvailableBytes: 900 * gib, Active: true},
}

func kinds(v Verdict) string {
	var out []string
	for _, x := range v.Violations {
		k := x.Kind
		if x.Fix != nil {
			k += ":" + x.Fix.Action + x.Fix.Pool
		}
		out = append(out, k)
	}
	return strings.Join(out, " ")
}

func TestJudge(t *testing.T) {
	d := virt.DiskPlace{Machine: "a", Target: "vda", Pool: "bulk", Format: "qcow2", CapacityBytes: 40 * gib}
	limited := d
	limited.IoTune = &virt.DiskIoTune{TotalIopsSec: 100, ReadBytesSec: 5}
	for _, c := range []struct {
		r    Rule
		d    virt.DiskPlace
		want string
	}{
		{Rule{Tier: "hdd", Pools: []string{"bulk"}}, d, ""},
		{Rule{Copies: 2}, d, "copies:movefast"},
		{Rule{Copies: 3}, d, "copies"}, // nothing here has three
		{Rule{Tier: "ssd"}, d, "tier"}, // LVM takes no image files
		{Rule{Encrypted: true, MaxIOPS: 500}, d, "limit:limit encryption:encrypt"},
		{Rule{MaxIOPS: 500}, limited, ""}, // tighter is fine
		{Rule{MinIOPS: 300}, limited, "minimum:limit"},
		{Rule{Copies: 2}, virt.DiskPlace{Pool: "elsewhere"}, "unknown"},
	} {
		if got := kinds(Judge(c.r, c.d, pools)); got != c.want {
			t.Errorf("%+v: %q, want %q", c.r, got, c.want)
		}
	}
	v := Judge(Rule{MaxMBps: 10}, limited, pools)
	if l := v.Violations[0].Fix.Limit; l.TotalBytesSec != 10_000_000 || l.ReadBytesSec != 0 || l.TotalIopsSec != 100 {
		t.Errorf("limit %+v", l) // libvirt refuses total next to read
	}
}

func TestRuleFor(t *testing.T) {
	rules := []Rule{{ID: "m"}, {ID: "d"}}
	as := []Assignment{{Machine: "A", Rule: "m"}, {Machine: "A", Target: "vdb", Rule: "d"}}
	if r, _ := RuleFor(rules, as, "a", "vda"); r.ID != "m" {
		t.Errorf("machine: %s", r.ID)
	}
	if r, _ := RuleFor(rules, as, "a", "vdb"); r.ID != "d" {
		t.Errorf("disk: %s", r.ID)
	}
	if _, ok := RuleFor(rules, as, "b", "vda"); ok {
		t.Error("a machine without a rule got one")
	}
	for _, bad := range []Rule{{}, {Name: "x"}, {Name: "x", MaxIOPS: 1}, {Name: "x", Tier: "tape"}, {Name: "x", MinIOPS: 900, MaxIOPS: 100}, {Name: "x", Pools: []string{"../a"}}} {
		if bad.Check() == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

func TestPlanMoves(t *testing.T) {
	now := time.Now()
	disks := []virt.DiskPlace{
		{Machine: "busy", Target: "vda", Pool: "bulk", CapacityBytes: 40 * gib},
		{Machine: "idle", Target: "vda", Pool: "fast", CapacityBytes: 40 * gib},
		{Machine: "between", Target: "vda", Pool: "bulk"},
		{Machine: "new", Target: "vda", Pool: "bulk"},
		{Machine: "rested", Target: "vda", Pool: "bulk"},
		{Machine: "ruled", Target: "vda", Pool: "bulk"},
	}
	heat := map[string]Heat{"busy/vda": {900, 2000, 1}, "idle/vda": {1, 20, 1}, "between/vda": {100, 100, 1}, "new/vda": {900, 900, 0.1},
		"rested/vda": {900, 900, 1}, "ruled/vda": {900, 900, 1}}
	got := PlanMoves(DefaultTiering(), disks, pools, heat, map[string]time.Time{"rested/vda": now.Add(-time.Hour)},
		func(m, _ string) (Rule, bool) { return Rule{Tier: "hdd"}, m == "ruled" }, now)
	if len(got) != 2 || got[0].Machine != "idle" || got[0].To != "bulk" || got[1].Machine != "busy" || got[1].To != "fast" {
		t.Fatalf("%+v", got)
	}
	n := DefaultTiering()
	n.From, n.To = 22, 4
	for h, want := range map[int]bool{23: true, 3: true, 4: false, 12: false} {
		if n.Open(time.Date(2026, 1, 1, h, 0, 0, 0, time.Local)) != want {
			t.Errorf("hour %d", h)
		}
	}
	n.HotIOPS, n.ColdIOPS = 10, 9
	if n.Check() == nil {
		t.Error("settings without a gap passed")
	}
}

type fakeHost struct {
	places []virt.DiskPlace
	set    []virt.DiskIoTune
}

func (f *fakeHost) DiskPlaces() ([]virt.DiskPlace, error) { return f.places, nil }
func (f *fakeHost) ListPools() ([]virt.Pool, error) {
	return []virt.Pool{{Name: "p", Type: "dir", Active: true}}, nil
}
func (f *fakeHost) SetDiskQoSLive(uuid, target string, q virt.DiskIoTune) error {
	f.set = append(f.set, q)
	for i := range f.places {
		if f.places[i].Machine == uuid {
			f.places[i].IoTune = &q
		}
	}
	return nil
}

func TestNoisyDiskIsLimitedAndReleased(t *testing.T) {
	h := &fakeHost{places: []virt.DiskPlace{{Machine: "loud", Name: "loud", Target: "vda", Pool: "p", Running: true}, {Machine: "quiet", Name: "quiet", Target: "vda", Pool: "p", Running: true}}}
	prefix := filepath.Join(t.TempDir(), "rules")
	s, err := Open(prefix, h, history.New(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	set := s.Settings()
	set.Noisy.Mode = Auto
	if err := s.SetSettings(set); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := func(d time.Duration, loud, wait float64) {
		for end := now.Add(d); now.Before(end); now = now.Add(5 * time.Second) {
			s.Observe(live.Snapshot{Time: now, Connected: true, Domains: []live.DomainLive{
				{Domain: virt.Domain{UUID: "loud", Name: "loud"}, Disks: []live.DiskLive{{Name: "vda", WriteIops: loud, WriteLatencyMs: 5}}},
				{Domain: virt.Domain{UUID: "quiet", Name: "quiet"}, Disks: []live.DiskLive{{Name: "vda", ReadIops: 50, ReadLatencyMs: wait}}}}})
			s.watch(now)
		}
	}
	run(5*time.Minute, 40, 2)
	run(30*time.Second, 9000, 80)
	if len(h.set) != 0 {
		t.Fatal("limited after half a minute")
	}
	run(time.Minute, 9000, 80)
	if len(h.set) != 1 || h.set[0].TotalIopsSec != 4500 || len(s.Caps()) != 1 {
		t.Fatalf("limits %+v", h.set)
	}
	if e := s.Events()[0]; e.Kind != "limit" || !strings.Contains(e.Text, "80 ms instead of 5 ms") {
		t.Errorf("event %+v", e)
	}
	run(9*time.Minute, 4500, 2)
	if len(h.set) != 1 {
		t.Fatal("released too early")
	}
	run(3*time.Minute, 4500, 2)
	if len(h.set) != 2 || h.set[1] != (virt.DiskIoTune{}) || len(s.Caps()) != 0 {
		t.Fatalf("not released: %+v", h.set)
	}
	// A limit somebody changed meanwhile is not touched, and switching off releases ours.
	run(2*time.Minute, 9000, 80)
	h.places[0].IoTune = &virt.DiskIoTune{TotalIopsSec: 7}
	set.Noisy.Mode = Off
	_ = s.SetSettings(set)
	n := len(h.set)
	s.watch(now)
	if len(h.set) != n || len(s.Caps()) != 0 {
		t.Error("somebody's limit was overwritten")
	}
}
