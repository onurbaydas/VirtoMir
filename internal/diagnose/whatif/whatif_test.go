package whatif

import (
	"testing"
	"time"

	d "github.com/onurbaydas/virtomir/internal/diagnose"
	"github.com/onurbaydas/virtomir/internal/ha"
	"github.com/onurbaydas/virtomir/internal/placement"
)

var nfs = d.Pool{Name: "nfs", Type: "netfs", Source: "nas:/vms", Shared: true, Active: true}

func vm(name string, mem uint64, shared bool) d.Machine {
	pool := "local"
	if shared {
		pool = "nfs"
	}
	return d.Machine{UUID: name, Name: name, State: "running", MemMiB: mem, Disks: []d.Disk{{Target: "vda", Pool: pool, Shared: shared}}, NICs: []d.NIC{{Network: "lan"}}}
}

func host(id string, mem, used uint64, ms ...d.Machine) d.Inventory {
	return d.Inventory{HostID: id, Host: "hv-" + id, MemMiB: mem, MemUsedMiB: used, Machines: ms,
		Pools: []d.Pool{nfs, {Name: "local", Type: "dir"}}, Networks: []d.Network{{Name: "lan", Mode: "bridge"}}}
}

func policy(names ...string) []ha.VMPolicy {
	var out []ha.VMPolicy
	for _, n := range names {
		out = append(out, ha.VMPolicy{UUID: n, Enabled: true})
	}
	return out
}

func world() World {
	a := host("a", 64000, 40000, vm("web", 8000, true), vm("db", 16000, true), vm("old", 4000, false), vm("free", 2000, true))
	a.Forwards = []d.Forward{{Protocol: "tcp", HostPort: "443", Network: "lan", Machine: "web"}}
	last := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	a.Backups = d.Backups{Dir: "/backup", Schedules: []d.Schedule{{Kind: "backup", Enabled: true}}, Last: map[string]time.Time{"old": last}}
	b := host("b", 64000, 50000, vm("x", 10000, true))
	b.Replications = []d.Replication{{Source: "tank/x", TargetHost: "hv-a", Enabled: true}}
	c := host("c", 64000, 40000, vm("y", 20000, true))
	return World{Hosts: []d.Inventory{a, b, c}, HA: HA{On: true, Members: 3, Policies: policy("db", "web", "old", "x", "y"), Fenced: map[string]bool{"a": true}}}
}

func names(fs []Fate) map[string]string {
	out := map[string]string{}
	for _, f := range fs {
		out[f.Name] = f.To
	}
	return out
}

func TestSuddenHostFailure(t *testing.T) {
	r, err := Simulate(world(), Target{Kind: "host", Host: "a"})
	if err != nil {
		t.Fatal(err)
	}
	moves, stops := names(r.Moves), names(r.Stops)
	// db goes first and to the emptiest host; web then to the other one.
	if len(moves) != 2 || moves["db"] != "hv-c" || moves["web"] != "hv-b" {
		t.Errorf("moves %v", moves)
	}
	if _, ok := stops["old"]; len(stops) != 2 || !ok {
		t.Errorf("stops %v", stops) // a local disk, and one without protection
	}
	if r.Quorum == nil || !r.Quorum.Kept || r.Quorum.Votes != 2 {
		t.Errorf("%+v", r.Quorum)
	}
	if len(r.Services) != 1 || r.Services[0].String() != "Port 443/tcp of hv-a no longer leads to web." {
		t.Errorf("%v", r.Services)
	}
	if len(r.Backups) != 3 { // a schedule, the folder, a replication target
		t.Errorf("%v", r.Backups)
	}
	if r.Hosts[0].Free != 6000 || r.Hosts[1].Free != 8000 || r.Hosts[0].Arrive != 1 {
		t.Errorf("%+v", r.Hosts)
	}
	if r.Next == nil || r.Next.Fits || r.Next.Host != "hv-c" || r.Next.ShortMiB != 36000 {
		t.Errorf("%+v", r.Next)
	}
	if r.Summary.String() != "2 running machines stop, 2 go on elsewhere." {
		t.Error(r.Summary)
	}
}

func TestPlannedAndRules(t *testing.T) {
	w := world()
	w.Hosts[0].Machines[2].Hostdevs = 1
	w.Rules = []placement.Rule{{ID: "1", Name: "apart", Kind: placement.VMAntiAffinity, Enabled: true, Strength: placement.Must, Domains: []string{"db", "y"}}}
	r, err := Simulate(w, Target{Kind: "host", Host: "a", Planned: true})
	if err != nil {
		t.Fatal(err)
	}
	moves, stops := names(r.Moves), names(r.Stops)
	if _, ok := stops["db"]; !ok || len(stops) != 2 || len(moves) != 2 { // only c has 16000 free, and y is there
		t.Errorf("stops %v moves %v", stops, moves)
	}
}

func TestTwoHostsHaveNoMajority(t *testing.T) {
	w := world()
	w.Hosts, w.HA.Members = w.Hosts[:2], 2
	r, _ := Simulate(w, Target{Kind: "host", Host: "a"})
	if len(r.Moves) != 0 || r.Quorum.Kept {
		t.Errorf("%+v %+v", r.Moves, r.Quorum)
	}
	w.HA.Witness = true
	if r, _ = Simulate(w, Target{Kind: "host", Host: "a"}); len(r.Moves) == 0 || !r.Quorum.Kept {
		t.Errorf("with a witness: %+v %+v", r.Moves, r.Quorum)
	}
}

func TestPoolAndNetwork(t *testing.T) {
	w := world()
	r, err := Simulate(w, Target{Kind: "pool", Host: "b", Name: "nfs"})
	if err != nil || len(r.Stops) != 5 || len(r.Services) != 1 { // on every host that has it
		t.Fatalf("%v %+v", err, r)
	}
	r, _ = Simulate(w, Target{Kind: "pool", Host: "a", Name: "local"})
	if len(r.Stops) != 1 || r.Stops[0].Backup == nil {
		t.Fatalf("%+v", r.Stops)
	}
	w.Hosts[0].Backups.Pool = "local"
	r, _ = Simulate(w, Target{Kind: "pool", Host: "a", Name: "local"})
	if r.Stops[0].Backup != nil || len(r.Backups) != 1 || len(r.Advice) != 2 {
		t.Fatalf("%+v", r)
	}
	w.Hosts[0].Machines[0].NICs = append(w.Hosts[0].Machines[0].NICs, d.NIC{Network: "other"})
	r, _ = Simulate(w, Target{Kind: "network", Host: "a", Name: "lan"})
	if len(r.Cut) != 4 || len(r.Stops) != 0 {
		t.Fatalf("%+v", r.Cut)
	}
	if _, err := Simulate(w, Target{Kind: "pool", Host: "a", Name: "nope"}); err == nil {
		t.Error("unknown pool accepted")
	}
}

func TestEnough(t *testing.T) {
	c := Enough(world())
	if !c.Enough || c.Hosts[0].Host != "hv-a" { // a has two machines that stay off
		t.Errorf("%+v", c)
	}
	w := world()
	w.Hosts[1].MemUsedMiB, w.Hosts[2].MemUsedMiB = 60000, 55000
	if c = Enough(w); c.Enough || c.Summary.T != "No: when {host} dies, {size} of memory are missing on the others." {
		t.Errorf("%+v", c)
	}
	w.Hosts = w.Hosts[:1]
	if c = Enough(w); c.Enough {
		t.Error("one host is never enough")
	}
}
