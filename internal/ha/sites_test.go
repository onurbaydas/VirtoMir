package ha

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

var fourHosts = []Node{{"a", "alpha"}, {"b", "bravo"}, {"c", "charlie"}, {"d", "delta"}}

func TestSiteStates(t *testing.T) {
	two := map[string]string{"a": "north", "b": "north", "c": "south", "d": "south"}
	runs := map[string]int{"a": 2, "c": 1}
	for _, tc := range []struct {
		name    string
		cfg     Config
		sites   map[string]string
		quorate [2]bool // north lost, south lost
		byHand  [2][]string
		split   bool
	}{
		{"even, no witness", Config{Watchdog: true}, two, [2]bool{false, false}, [2][]string{{}, {}}, false},
		{"lease witness elsewhere", Config{Watchdog: true, Witness: "lease://w:1"}, two, [2]bool{true, true}, [2][]string{{}, {}}, false},
		{"lease witness, no watchdog", Config{Witness: "lease://w:1"}, two, [2]bool{true, true}, [2][]string{{"a"}, {"c"}}, false},
		{"TCP witness votes for both", Config{Watchdog: true, Witness: "w:22"}, two, [2]bool{true, true}, [2][]string{{"a"}, {"c"}}, true},
		{"witness in the north", Config{Watchdog: true, Witness: "lease://w:1", WitnessSite: "north"}, two, [2]bool{false, true}, [2][]string{{}, {}}, false},
		{"three and one", Config{Watchdog: true}, map[string]string{"a": "north", "b": "north", "c": "north", "d": "south"}, [2]bool{false, true}, [2][]string{{}, {}}, false},
	} {
		got := siteStates(tc.cfg, fourHosts, tc.sites, runs)
		if len(got) != 2 || got[0].Name != "north" || got[1].Name != "south" {
			t.Fatalf("%s: sites %+v", tc.name, got)
		}
		for i, s := range got {
			if s.Quorate != tc.quorate[i] || !slices.Equal(s.ByHand, tc.byHand[i]) || s.Split != (tc.split && s.Quorate) {
				t.Errorf("%s: %+v", tc.name, s)
			}
		}
	}
	if got := siteStates(Config{}, fourHosts, map[string]string{"a": "north", "b": "north"}, nil); len(got) != 0 {
		t.Errorf("one site is no site: %+v", got)
	}
}

// siteManager is alpha and bravo in the north, charlie and delta in the south.
func siteManager(t *testing.T, hv *fakeHV, st Settings) (*Manager, *fakeCluster, *clock) {
	t.Helper()
	m, fc, clk, store := newTestManager(t, "a", hv)
	fc.nodes = fourHosts
	m.Sites = func() map[string]string {
		return map[string]string{"a": "north", "b": "north", "c": "south", "d": "south"}
	}
	m.lease = func(context.Context, string, string, string, time.Duration) (bool, error) { return true, nil }
	if _, err := store.UpdateSettings(st); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"v1", "v2"} {
		if _, err := store.SetPolicy(VMPolicy{UUID: id, Name: id, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	return m, fc, clk
}

// A machine stays in its own site while a host is left there, whatever room the others have.
func TestRestartPrefersOwnSite(t *testing.T) {
	m, fc, _ := siteManager(t, &fakeHV{}, Settings{})
	fc.reports["d"] = Report{NodeID: "d", MemTotalKiB: 64 << 20, MemFreeKiB: 8 << 20}
	m.Tick(context.Background())
	m.Accept([]Replica{{UUID: "v1", Name: "v1", Owner: "c", Running: true, MemoryKiB: 4 << 20}})
	sim, err := m.Simulate("c")
	if err != nil || len(sim.Steps) != 1 || sim.Steps[0].Target != "delta" {
		t.Errorf("simulated %+v, %v", sim, err)
	}
	fc.reports["d"] = Report{NodeID: "d", MemTotalKiB: 64 << 20, MemFreeKiB: 1 << 20}
	m.Tick(context.Background())
	if sim, _ = m.Simulate("c"); sim.Steps[0].Target != "alpha" {
		t.Errorf("delta is full: %+v", sim.Steps)
	}
}

func TestSimulateSite(t *testing.T) {
	m, fc, _ := siteManager(t, &fakeHV{}, Settings{AutoFailover: true, Witness: "lease://w:1", Watchdog: true, WatchdogTimeoutSec: 60,
		FenceAgents: map[string]FenceAgent{"c": {Driver: "ipmi", Endpoint: "bmc-c"}}})
	for _, id := range []string{"c", "d"} {
		fc.reports[id] = Report{NodeID: id, WatchdogArmed: true, WatchdogTimeoutSec: 60}
	}
	// 32 GiB are free on bravo, 48 on alpha: the second machine fits only bravo then.
	m.Tick(context.Background())
	m.Accept([]Replica{
		{UUID: "v1", Name: "v1", Owner: "c", Running: true, MemoryKiB: 30 << 20},
		{UUID: "v2", Name: "v2", Owner: "d", Running: true, MemoryKiB: 30 << 20},
	})
	events := len(m.Status().Events)
	// Apart from each other, by host.
	m.FilterTargets = func(r Replica, cs []Node, on map[string]string) []Node {
		if on["v1"] == "c" || on["v2"] == "d" {
			t.Error("a machine of the lost site still counts as running there")
		}
		return slices.DeleteFunc(slices.Clone(cs), func(n Node) bool { return on["v1"] == n.ID })
	}
	sim, err := m.SimulateSite("south")
	if err != nil || !sim.Quorate || !sim.CanRecover || !strings.Contains(sim.Fencing, "watchdog (60s)") || !slices.Equal(sim.Hosts, []string{"charlie", "delta"}) {
		t.Fatalf("%+v, %v", sim, err)
	}
	if len(sim.Steps) != 2 || sim.Steps[0].Target != "alpha" || sim.Steps[1].Target != "bravo" {
		t.Errorf("steps %+v", sim.Steps)
	}
	if n := len(m.Status().Events); n != events {
		t.Errorf("a simulation wrote %d events", n-events)
	}
	if _, err := m.SimulateSite("west"); err == nil {
		t.Error("there is no west")
	}
}

// The whole south loses its power, BMCs included: its watchdogs are proof enough, and asking
// the BMCs holds up neither the heartbeat nor this host's own watchdog.
func TestSiteLostWithItsBMCs(t *testing.T) {
	hv := &fakeHV{adopt: true}
	m, fc, clk := siteManager(t, hv, Settings{AutoFailover: true, FailoverTimeoutSec: 10, HeartbeatIntervalSec: 1, Witness: "lease://w:1", Watchdog: true, WatchdogTimeoutSec: 10,
		FenceAgents: map[string]FenceAgent{"c": {Driver: "ipmi", Endpoint: "bmc-c"}, "d": {Driver: "ipmi", Endpoint: "bmc-d"}}})
	release := make(chan struct{})
	m.fencer = &Fencer{Poll: time.Millisecond, Run: func(context.Context, []string, string, ...string) ([]byte, error) {
		<-release
		return nil, errors.New("no route to host")
	}}
	fc.reports["c"] = Report{NodeID: "c", WatchdogArmed: true, WatchdogTimeoutSec: 10}
	m.Tick(context.Background())
	m.Accept([]Replica{{UUID: "v1", Name: "v1", Owner: "c", OwnerName: "charlie", Running: true, XML: "<domain/>", MemoryKiB: 1 << 20}})
	fc.down["c"], fc.down["d"] = true, true
	clk.add(11 * time.Second)
	done := make(chan struct{})
	go func() { m.Tick(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the heartbeat waits for a BMC that does not answer")
	}
	m.waitRecovery(t, "c", "fencing")
	close(release)
	m.waitRecovery(t, "c", "failed")
	clk.add(time.Second)
	m.Tick(context.Background())
	m.waitRecovery(t, "c", "waiting-watchdog")
	if len(hv.actions) != 0 {
		t.Fatalf("started before the watchdog was due: %v", hv.actions)
	}
	clk.add(25*time.Second + watchdogMargin)
	m.Tick(context.Background())
	m.waitRecovery(t, "c", "done")
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.recovered) == 0 && (len(hv.doms) == 0 || hv.doms[0].State != virt.StateRunning) {
		t.Error("v1 runs nowhere")
	}
}

// Without a watchdog a BMC that does not answer proves nothing.
func TestUnreachableBMCAloneIsNoProof(t *testing.T) {
	m, fc, clk := siteManager(t, &fakeHV{adopt: true}, Settings{AutoFailover: true, FailoverTimeoutSec: 10, HeartbeatIntervalSec: 1, Witness: "lease://w:1",
		FenceAgents: map[string]FenceAgent{"c": {Driver: "ipmi", Endpoint: "bmc-c"}}})
	m.fencer = &Fencer{Poll: time.Millisecond, Run: func(context.Context, []string, string, ...string) ([]byte, error) {
		return nil, errors.New("no route to host")
	}}
	m.Tick(context.Background())
	m.Accept([]Replica{{UUID: "v1", Name: "v1", Owner: "c", Running: true, XML: "<domain/>"}})
	fc.down["c"] = true
	for range 5 {
		clk.add(40 * time.Second)
		m.Tick(context.Background())
		m.waitRecovery(t, "c", "failed")
	}
	if len(fc.recovered) != 0 {
		t.Error("restarted a machine of a host nobody knows to be off")
	}
}
