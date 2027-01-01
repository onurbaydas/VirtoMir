package diagnose

import (
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/alerts"
)

func alert(id string, k alerts.Kind, subject string, ago, lasted time.Duration) HostAlert {
	a := alerts.Alert{ID: id, Kind: k, Severity: alerts.Warning, Subject: subject, SubjectID: subject, Started: now.Add(-ago)}
	if lasted > 0 {
		end := a.Started.Add(lasted)
		a.Resolved = &end
	}
	return HostAlert{Alert: a, HostID: "h1", Host: "hv1"}
}

func TestIncidents(t *testing.T) {
	invs := map[string]Inventory{"h1": {HostID: "h1", Pools: []Pool{{Name: "fast"}, {Name: "slow"}}, Machines: []Machine{
		{UUID: "db", Disks: []Disk{{Pool: "fast"}}}, {UUID: "web", Disks: []Disk{{Pool: "fast"}}}, {UUID: "other", Disks: []Disk{{Pool: "slow"}}}}}}
	pool := alert("p", alerts.PoolFree, "fast", 60*time.Minute, 0)
	db := alert("d", alerts.VMCrashed, "db", 20*time.Minute, 0) // long after, but the pool is still full
	db.Severity = alerts.Critical
	list := []HostAlert{db, alert("w", alerts.VMDown, "web", 18*time.Minute, 0), pool, alert("o", alerts.VMCrashed, "other", 19*time.Minute, time.Minute),
		alert("old", alerts.HostCPU, "hv1", 48*time.Hour, time.Hour)}
	changes := []Change{{Time: now.Add(-70 * time.Minute), User: "ada", Path: "/api/v1/storage/pools/fast/upload"}, {Time: now.Add(-65 * time.Minute), Machine: "other"}, {Time: now.Add(-10 * time.Minute)}}
	got := Incidents(list, invs, changes, now)
	if len(got) != 3 {
		t.Fatalf("%d incidents: %+v", len(got), got)
	}
	in := got[0]
	if in.ID != "p" || len(in.Alerts) != 3 || in.Severity != alerts.Critical || in.Ended != nil || in.Confidence < 80 {
		t.Errorf("%+v", in)
	}
	if len(in.Changes) != 1 || in.Changes[0].User != "ada" {
		t.Errorf("changes %+v", in.Changes)
	}
	if in.Cause.String() != "fast is the likely cause; 2 other alerts follow from it." {
		t.Error(in.Cause.String())
	}
	if got[1].ID != "o" || got[1].Ended == nil || got[2].ID != "old" || got[2].Confidence != 0 {
		t.Errorf("%+v", got[1:])
	}
}

func TestIncidentsOfSharedStorageSpanHosts(t *testing.T) {
	p := Pool{Name: "nfs", Type: "netfs", Source: "nas:/vms", Shared: true}
	invs := map[string]Inventory{
		"h1": {HostID: "h1", Pools: []Pool{p}},
		"h2": {HostID: "h2", Pools: []Pool{p}, Machines: []Machine{{UUID: "m", Disks: []Disk{{Pool: "nfs"}}}}},
	}
	m := alert("m", alerts.VMCrashed, "m", time.Minute, 0)
	m.HostID = "h2"
	got := Incidents([]HostAlert{alert("p", alerts.PoolFree, "nfs", 5*time.Minute, 0), m}, invs, nil, now)
	if len(got) != 1 || got[0].Root.ID != "p" {
		t.Fatalf("%+v", got)
	}
}
