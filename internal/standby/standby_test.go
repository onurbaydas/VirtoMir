package standby

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/imports"
)

// fakeCloud is a provider with a few machines.
type fakeCloud struct {
	clouds.Provider
	ms      map[string]*clouds.Machine
	made    []clouds.New
	opened  []string
	deleted []string
	fail    error
}

func (f *fakeCloud) Close() {}
func (f *fakeCloud) Regions(context.Context) ([]clouds.Choice, error) {
	return []clouds.Choice{{ID: "other"}, {ID: "eu-central-1"}}, nil
}
func (f *fakeCloud) Offer(context.Context, string) (clouds.Offer, error) {
	return clouds.Offer{Currency: "USD", Networks: []clouds.Choice{{ID: "net"}}, Sizes: []clouds.Size{
		{Name: "huge", VCPUs: 64, MemoryMiB: 99999, Monthly: 900}, {Name: "small", VCPUs: 1, MemoryMiB: 1024, Monthly: 5}, {Name: "fits", VCPUs: 2, MemoryMiB: 4096, Monthly: 20},
		{Name: "arm", VCPUs: 2, MemoryMiB: 4096, Monthly: 9, Arch: "arm64"}, {Name: "secret", VCPUs: 2, MemoryMiB: 2048}}}, nil
}
func (f *fakeCloud) Create(_ context.Context, n clouds.New, _ func(string)) (string, error) {
	if f.fail != nil {
		return "", f.fail
	}
	f.made = append(f.made, n)
	id := fmt.Sprintf("i-%d", len(f.made))
	f.ms[id] = &clouds.Machine{ID: id, Name: n.Name, State: "running", Addresses: []string{"203.0.113." + fmt.Sprint(len(f.made))}}
	return id, nil
}
func (f *fakeCloud) Machines(context.Context) (out []clouds.Machine, _ error) {
	for _, m := range f.ms {
		out = append(out, *m)
	}
	return out, nil
}
func (f *fakeCloud) Machine(_ context.Context, id string) (clouds.Detail, error) {
	if f.ms[id] == nil {
		return clouds.Detail{}, clouds.ErrGone
	}
	return clouds.Detail{Machine: *f.ms[id]}, nil
}
func (f *fakeCloud) Power(_ context.Context, id, _ string) error {
	f.ms[id].State = "stopped"
	return nil
}
func (f *fakeCloud) Delete(_ context.Context, id string) error {
	if f.ms[id].State != "stopped" {
		return errors.New("it runs")
	}
	delete(f.ms, id)
	f.deleted = append(f.deleted, id)
	return nil
}
func (f *fakeCloud) Allow(_ context.Context, id string, r clouds.Rule) error {
	f.opened = append(f.opened, id+":"+r.Ports)
	return nil
}

type fakeHost struct {
	load    Load
	joined  []string
	notices []string
}

func (h *fakeHost) Machine(uuid string) (Machine, error) {
	if uuid != "u1" {
		return Machine{}, missingf("no such machine")
	}
	return Machine{UUID: "u1", Name: "Web Şop", Arch: "x86_64", VCPUs: 2, MemoryMiB: 2048}, nil
}
func (h *fakeHost) Read(_ context.Context, _ string, f func(imports.Outgoing) error) error {
	return f(imports.Outgoing{Name: "web"})
}
func (h *fakeHost) Account(name string) (imports.Cloud, bool) {
	return imports.Cloud{Name: name, Kind: map[string]string{"aws": imports.AWS, "hz": imports.Hetzner}[name], Region: "eu-central-1"}, name == "aws" || name == "hz"
}
func (h *fakeHost) Load([]string) (Load, bool) { return h.load, true }
func (h *fakeHost) Join(_ context.Context, service, address string, port int, in bool) error {
	h.joined = append(h.joined, fmt.Sprintf("%s %s:%d %v", service, address, port, in))
	return nil
}
func (h *fakeHost) Changed(string)           {}
func (h *fakeHost) Notice(subject, _ string) { h.notices = append(h.notices, subject) }

type bench struct {
	*Service
	h         *fakeHost
	c         *fakeCloud
	clock     time.Time
	n         int
	discarded []string
	before    []map[string]*imports.Known
	fail      error
}

func newBench(t *testing.T) *bench {
	t.Helper()
	b := &bench{h: &fakeHost{}, c: &fakeCloud{ms: map[string]*clouds.Machine{"theirs": {ID: "theirs", Name: "theirs", State: "running"}}}, clock: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)}
	s, err := Open(t.TempDir(), b.h, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	b.Service, s.poll, s.now = s, time.Millisecond, func() time.Time { return b.clock }
	s.api = copyAPI{
		make: func(_ context.Context, _ imports.Cloud, _ imports.Outgoing, before map[string]*imports.Known, _ func(string)) (imports.Made, error) {
			if b.fail != nil {
				return imports.Made{}, b.fail
			}
			b.before = append(b.before, before)
			b.n++
			snap := fmt.Sprintf("snap-%d", b.n)
			return imports.Made{Image: fmt.Sprintf("ami-%d", b.n), Parts: []string{fmt.Sprintf("ami-%d", b.n), snap}, Known: map[string]*imports.Known{"vda": {Snapshot: snap, GiB: 1, Sums: map[int64][16]byte{3: {1}}}}}, nil
		},
		discard: func(_ context.Context, _ imports.Cloud, m imports.Made) error {
			b.discarded = append(b.discarded, m.Image)
			return nil
		},
		open: func(imports.Cloud) (clouds.Provider, error) { return b.c, nil },
	}
	return b
}

func quiet(string) {}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCopies(t *testing.T) {
	b := newBench(t)
	p := Plan{Machine: "u1", Account: "aws", Hours: 24, Keep: 2, Ports: "80, 443"}
	for name, bad := range map[string]Plan{
		"account": {Machine: "u1", Account: "x", Hours: 1, Keep: 1}, "no copies there": {Machine: "u1", Account: "hz", Hours: 1, Keep: 1},
		"hours": {Machine: "u1", Account: "aws", Keep: 1}, "keep": {Machine: "u1", Account: "aws", Hours: 1}, "ports": {Machine: "u1", Account: "aws", Hours: 1, Keep: 1, Ports: "http"},
	} {
		if err := b.SavePlan(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok(t, b.SavePlan(p))
	for range 3 {
		if x, _ := b.Plan("u1"); !b.due(x) {
			t.Error("due")
		}
		ok(t, b.CopyNow(t.Context(), "u1", quiet))
		if x, _ := b.Plan("u1"); b.due(x) {
			t.Error("not due right after one")
		}
		b.clock = b.clock.Add(25 * time.Hour)
	}
	if x, _ := b.Plan("u1"); len(x.Copies) != 2 || x.Copies[0].Image != "ami-2" || !slices.Equal(b.discarded, []string{"ami-1"}) {
		t.Errorf("%+v, deleted %v", x.Copies, b.discarded)
	}
	if b.before[0] != nil || b.before[2]["vda"].Snapshot != "snap-2" || len(b.before[2]["vda"].Sums) != 1 {
		t.Errorf("compared with %+v", b.before)
	}

	// A copy that fails keeps the old ones, and is told once.
	b.fail = errors.New("no more space")
	for range 2 {
		if err := b.CopyNow(t.Context(), "u1", quiet); err == nil {
			t.Error("no error")
		}
	}
	if x, _ := b.Plan("u1"); len(x.Copies) != 2 || x.Problem != "no more space" || len(b.h.notices) != 1 {
		t.Errorf("%+v %v", x, b.h.notices)
	}
	b.fail = nil
	p.Account = "hz"
	if err := b.SavePlan(p); err == nil {
		t.Error("the account changed below its copies")
	}

	// Started: the cheapest size that is large enough, its ports open, and no copies meanwhile.
	m, err := b.Start(t.Context(), "u1", "", quiet)
	ok(t, err)
	if n := b.c.made[0]; n.Image != "ami-3" || n.Size != "fits" || n.Region != "eu-central-1" || n.Network != "net" || !strings.HasPrefix(n.Name, "web-op-standby-") {
		t.Errorf("%+v", n)
	}
	if m.Address != "203.0.113.1" || m.Monthly != 20 || !slices.Equal(b.c.opened, []string{"i-1:80", "i-1:443"}) {
		t.Errorf("%+v %v", m, b.c.opened)
	}
	b.clock = b.clock.Add(99 * time.Hour)
	if x, _ := b.Plan("u1"); b.due(x) {
		t.Error("a copy would push out the one that runs")
	}
	for name, err := range map[string]error{"copy": b.CopyNow(t.Context(), "u1", quiet), "delete": b.DeletePlan(t.Context(), "u1", quiet)} {
		if !errors.Is(err, ErrBusy) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok(t, b.End(t.Context(), "u1", quiet))
	if !slices.Equal(b.c.deleted, []string{"i-1"}) || b.c.ms["theirs"] == nil {
		t.Error("deleted", b.c.deleted)
	}
	ok(t, b.DeletePlan(t.Context(), "u1", quiet))
	if len(b.discarded) != 3 || len(b.Plans()) != 0 {
		t.Error(b.discarded)
	}
}

// Nothing was made: the plan is free again.
func TestStartFails(t *testing.T) {
	b := newBench(t)
	ok(t, b.SavePlan(Plan{Machine: "u1", Account: "aws", Hours: 24, Keep: 1}))
	if _, err := b.Start(t.Context(), "u1", "", quiet); !errors.Is(err, ErrBusy) {
		t.Error("without a copy", err)
	}
	ok(t, b.CopyNow(t.Context(), "u1", quiet))
	b.c.fail = errors.New("no quota")
	if _, err := b.Start(t.Context(), "u1", "", quiet); err == nil {
		t.Error("no error")
	}
	if p, _ := b.Plan("u1"); p.Started != nil {
		t.Errorf("%+v", p.Started)
	}
}

func TestOverflow(t *testing.T) {
	b := newBench(t)
	r := Rule{Name: "Shop", On: true, Account: "hz", Region: "r", Size: "small", Image: "shop", Metric: "cpu", Above: 80, Below: 40, Minutes: 5, Max: 2, Service: "svc", Port: 8080}
	bad := r
	bad.Below = 75
	if _, err := b.SaveRule(bad); !errors.Is(err, ErrInvalid) {
		t.Error("they would come and go", err)
	}
	r, err := b.SaveRule(r)
	ok(t, err)
	look := func(load float64, minutes int) int {
		t.Helper()
		b.h.load = Load{CPU: load}
		for range minutes {
			b.Look(t.Context(), r.ID)
			b.clock = b.clock.Add(time.Minute)
		}
		x, err := b.rule(r.ID)
		ok(t, err)
		return len(x.Out)
	}
	if n := look(95, 5); n != 0 {
		t.Error("too early:", n)
	}
	if n := look(60, 1); n != 0 { // it was calm for a moment: count again
		t.Error(n)
	}
	if n := look(95, 5); n != 0 {
		t.Error("counted on:", n)
	}
	if n := look(95, 1); n != 1 {
		t.Error("one:", n)
	}
	if n := look(95, 30); n != 2 {
		t.Error("never more than two:", n)
	}
	if !slices.Equal(b.h.joined, []string{"svc 203.0.113.1:8080 true", "svc 203.0.113.2:8080 true"}) || !slices.Contains(b.c.opened, "i-1:8080") {
		t.Error(b.h.joined, b.c.opened)
	}
	if n := look(60, 30); n != 2 {
		t.Error("between the limits nothing happens:", n)
	}
	if n := look(10, 30); n != 0 || b.h.joined[2] != "svc 203.0.113.2:8080 false" || !slices.Equal(b.c.deleted, []string{"i-2", "i-1"}) {
		t.Error("calm again:", n, b.h.joined, b.c.deleted)
	}

	// VirtoMir stopped while a machine was being made: it is found by its name and deleted.
	b.c.ms["i-x"] = &clouds.Machine{ID: "i-x", Name: "shop-lost", State: "running"}
	ok(t, b.changeRule(r.ID, func(x *Rule) { x.Out = []Spare{{Name: "shop-lost"}} }))
	if n := look(60, 1); n != 0 || b.c.ms["i-x"] != nil {
		t.Error("left over", n)
	}

	// A failure is told once and not tried again at once.
	b.c.fail = errors.New("no quota")
	look(95, 9)
	if x, _ := b.rule(r.ID); x.Problem != "no quota" || len(x.Out) != 0 {
		t.Errorf("%+v", x)
	}
	tries := len(b.h.notices)
	if look(95, 5); len(b.h.notices) != tries {
		t.Error("asked again during the pause")
	}
	b.c.fail = nil
	look(95, 20)
	ok(t, b.DeleteRule(t.Context(), r.ID, quiet))
	if len(b.c.ms) != 1 || b.c.ms["theirs"] == nil || len(b.Rules()) != 0 {
		t.Errorf("left: %v", b.c.ms)
	}
}
