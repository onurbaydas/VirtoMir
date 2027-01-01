package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digitalocean/go-libvirt"

	"github.com/onurbaydas/virtomir/internal/resilience/power"
	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// movingBackend moves made-up machines between two nodes.
type movingBackend struct {
	*fakeBackend
	mu     *sync.Mutex
	doms   []virt.Domain
	to     *movingBackend
	shared bool
}

func (b *movingBackend) ListDomains() ([]virt.Domain, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.doms), nil
}
func (b *movingBackend) PlanMigration(uuid string) (virt.MigrationSource, error) {
	return virt.MigrationSource{UUID: uuid, Name: "web", Disks: []virt.LiveDisk{{Target: "vda", Path: "/p/web.qcow2", Writable: true, Network: b.shared}}}, nil
}
func (b *movingBackend) CheckPaths([]string) ([]virt.PathCheck, error) {
	return []virt.PathCheck{{Exists: b.shared, Network: b.shared, Pool: "default"}}, nil
}
func (b *movingBackend) MigrateBegin(string, libvirt.DomainMigrateFlags, []string) ([]byte, string, error) {
	return nil, "<domain/>", nil
}
func (b *movingBackend) MigratePrepare(string, string, string, []byte, libvirt.DomainMigrateFlags, []string) ([]byte, string, error) {
	return nil, "", nil
}
func (b *movingBackend) MigratePerform(context.Context, string, string, []byte, libvirt.DomainMigrateFlags, []string, func(string)) ([]byte, error) {
	return nil, nil
}
func (b *movingBackend) MigrateFinish(string, string, []byte, libvirt.DomainMigrateFlags, []string, bool) ([]byte, error) {
	return nil, nil
}
func (b *movingBackend) MigrateConfirm(uuid string, _ []byte, _ libvirt.DomainMigrateFlags, _ []string, cancelled bool) error {
	if cancelled {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.doms, func(d virt.Domain) bool { return d.UUID == uuid })
	b.to.doms = append(b.to.doms, b.doms[i])
	b.doms = slices.Delete(b.doms, i, i+1)
	return nil
}
func (b *movingBackend) RemoveImage(string) error       { return nil }
func (b *movingBackend) HostCPU() (virt.HostCPU, error) { return virt.HostCPU{}, nil }

func schedulesFor(t *testing.T, n *testNode) *schedule.Scheduler {
	t.Helper()
	s, err := schedule.Open(filepath.Join(t.TempDir(), "schedules.json"), t.TempDir(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	n.api.schedules = s
	return s
}

// A host is emptied and switched off, and the automatic backup of its machine goes with it.
func TestEmptyAHostAndSwitchItOff(t *testing.T) {
	a, b := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil)
	var mu sync.Mutex
	onA := &movingBackend{fakeBackend: a.backend, mu: &mu}
	onB := &movingBackend{fakeBackend: b.backend, mu: &mu, to: onA, doms: []virt.Domain{{UUID: watchedVM, Name: "web", State: virt.StateRunning, MaxMemoryKiB: 1 << 20}}}
	a.api.backend, b.api.backend = onA, onB
	joinNodes(t, a, b)
	powerOf(a)
	pb := powerOf(b)
	room := [][]byte{[]byte(`{"host":{"memTotalKiB":33554432,"memUsedKiB":1048576}}`)}
	a.lv.backlog, b.lv.backlog = room, room
	sa, sb := schedulesFor(t, a), schedulesFor(t, b)
	sc, err := sb.Put(schedule.Schedule{Kind: schedule.Backups, Domain: watchedVM, Enabled: true, Every: "daily", At: "03:00", Keep: 3})
	if err != nil {
		t.Fatal(err)
	}

	b.api.resilience.power.tick(t.Context(), time.Now()) // it tells the others about its network card
	admin, idB := a.signIn(t, "onur"), b.store.SelfID()
	path := "/api/v1/resilience/power"
	var v powerView
	_, out := admin.req("GET", path, "")
	if json.Unmarshal([]byte(out), &v) != nil || len(v.Hosts) != 2 || !v.Hosts[1].CanEmpty || v.Hosts[0].CanEmpty || len(v.Hosts[1].Blockers) != 1 {
		t.Fatalf("view: %s", out)
	}
	if resp, out := admin.req("POST", path+"/"+idB+"/sleep", ""); resp.StatusCode != 409 || !strings.Contains(out, "a machine runs on it") {
		t.Errorf("without emptying: %d %s", resp.StatusCode, out)
	}
	if resp, out := admin.req("POST", path+"/"+idB+"/sleep", `{"empty":true}`); resp.StatusCode != 409 || !strings.Contains(out, "only this host has") {
		t.Errorf("a disk of its own: %d %s", resp.StatusCode, out)
	}
	onA.shared, onB.shared = true, true
	pb.who = "onur pts/0"
	if resp, out := admin.req("POST", path+"/"+idB+"/sleep", `{"empty":true}`); resp.StatusCode != 409 || !strings.Contains(out, "signed in") {
		t.Errorf("something else keeps it on: %d %s", resp.StatusCode, out)
	}
	pb.who = ""
	if d, _ := onB.ListDomains(); len(d) != 1 {
		t.Fatal("moved all the same")
	}

	resp, out := admin.req("POST", path+"/"+idB+"/sleep", `{"empty":true}`)
	if resp.StatusCode != 202 || !strings.Contains(out, emptyJob) {
		t.Fatalf("empty: %d %s", resp.StatusCode, out)
	}
	until(t, "poweroff", func() bool { pb.mu.Lock(); defer pb.mu.Unlock(); return pb.offs == 1 })
	if d, _ := onA.ListDomains(); len(d) != 1 {
		t.Error("the machine is gone")
	}
	if got := sa.List(watchedVM); len(got) != 1 || got[0].ID != sc.ID || got[0].Every != "daily" || len(sb.List("")) != 0 {
		t.Errorf("its backups: there %+v, here %+v", got, sb.List(""))
	}
	until(t, "the host is not being emptied", func() bool { return len(b.api.lcmMaintenance()) == 0 })
}

// Schedules leave a host only for a member that has the machine and has written them down.
func TestSchedulesStayWithoutATaker(t *testing.T) {
	a, b := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	sb := schedulesFor(t, b)
	for _, d := range []string{watchedVM, "incus:web"} {
		if _, err := sb.Put(schedule.Schedule{Kind: schedule.Backups, Domain: d, Enabled: true, Every: "daily", At: "03:00", Keep: 3}); err != nil {
			t.Fatal(err)
		}
	}
	b.api.handOverSchedules(t.Context())
	if len(sb.List("")) != 2 {
		t.Error("handed to a member that does not have the machine")
	}
	a.backend.domains = []virt.Domain{{UUID: strings.ToUpper(watchedVM), Name: "web"}}
	b.api.handOverSchedules(t.Context())
	if len(sb.List("")) != 2 {
		t.Error("given up although the member cannot keep schedules")
	}
	sa := schedulesFor(t, a)
	b.api.handOverSchedules(t.Context())
	b.api.handOverSchedules(t.Context())
	if len(sa.List("")) != 1 || len(sb.List("")) != 1 || sb.List("")[0].Domain != "incus:web" {
		t.Errorf("there %+v, here %+v", sa.List(""), sb.List(""))
	}
	if resp, _ := a.signIn(t, "onur").req("POST", "/api/v1/cluster/peer/schedules", `{"schedules":[]}`); resp.StatusCode < 400 {
		t.Errorf("a user wrote schedules as a member: %d", resp.StatusCode)
	}
}

// The coordinator empties a host by itself once the others could carry it for long enough.
func TestGatherByItself(t *testing.T) {
	a, b := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	lead, other := a, b
	if b.store.SelfID() < a.store.SelfID() {
		lead, other = b, a
	}
	var mu sync.Mutex
	to := &movingBackend{fakeBackend: lead.backend, mu: &mu, shared: true}
	from := &movingBackend{fakeBackend: other.backend, mu: &mu, shared: true, to: to, doms: []virt.Domain{{UUID: watchedVM, Name: "web", State: virt.StateRunning, MaxMemoryKiB: 1 << 20}}}
	lead.api.backend, other.api.backend = to, from
	powerOf(lead)
	p := powerOf(other)
	room := [][]byte{[]byte(`{"host":{"memTotalKiB":33554432,"memUsedKiB":1048576}}`)}
	a.lv.backlog, b.lv.backlog = room, room
	id := other.store.SelfID()
	if resp, out := lead.signIn(t, "onur").req("PUT", "/api/v1/resilience/power", `{"auto":true,"gather":true,"idleMinutes":30,"maySleep":["`+id+`"]}`); resp.StatusCode != 200 || !strings.Contains(out, `"gather":true`) {
		t.Fatalf("settings: %d %s", resp.StatusCode, out)
	}
	tick := lead.api.resilience.power.tick
	now := time.Now()
	tick(t.Context(), now)
	tick(t.Context(), now.Add(time.Hour))
	if d, _ := from.ListDomains(); len(d) != 1 {
		t.Fatal("emptied a host nobody has ever switched on from here")
	}
	if _, err := lead.api.resilience.power.book.Change(func(b *power.Book) error {
		h := b.Hosts[id]
		h.Proven = true
		b.Hosts[id] = h
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tick(t.Context(), now)
	tick(t.Context(), now.Add(31*time.Minute))
	until(t, "poweroff", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.offs == 1 })
	h := lead.api.resilience.power.book.Get().Hosts[id]
	if !h.Asleep || h.GatherTried.IsZero() || h.By != "host power" {
		t.Errorf("%+v", h)
	}
}
