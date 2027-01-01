package desktops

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
)

const tmpl, tmpl2 = "aaaa", "bbbb"

type fakeHost struct {
	ms      []Machine
	n       int
	fail    error
	deleted []string
}

func (f *fakeHost) Machines() ([]Machine, error) { return slices.Clone(f.ms), nil }

func (f *fakeHost) Make(_ context.Context, template, name string, _ int, _ uint64) (string, error) {
	if f.fail != nil {
		return "", f.fail
	}
	f.n++
	id := fmt.Sprintf("D%d", f.n)
	f.ms = append(f.ms, Machine{UUID: id, Name: name, Running: true, LinkedFrom: template})
	return id, nil
}

func (f *fakeHost) set(uuid string, on bool) {
	for i := range f.ms {
		if strings.EqualFold(f.ms[i].UUID, uuid) {
			f.ms[i].Running, f.ms[i].Off = on, !on
		}
	}
}
func (f *fakeHost) Start(uuid string) error    { f.set(uuid, true); return nil }
func (f *fakeHost) Shutdown(uuid string) error { f.set(uuid, false); return nil }
func (f *fakeHost) Delete(uuid string) error {
	f.deleted = append(f.deleted, strings.ToLower(uuid))
	f.ms = slices.DeleteFunc(f.ms, func(m Machine) bool { return strings.EqualFold(m.UUID, uuid) })
	return nil
}
func (f *fakeHost) MemoryMiB() uint64 { return 16384 }

func bench(t *testing.T, p Pool) (*Service, *fakeHost, *time.Time) {
	t.Helper()
	h := &fakeHost{ms: []Machine{
		{UUID: tmpl, Name: "win", Off: true, Template: true, MemoryMiB: 2048},
		{UUID: tmpl2, Name: "win2", Off: true, Template: true, MemoryMiB: 2048},
		{UUID: "cccc", Name: "db", Running: true, MemoryMiB: 2048},
	}}
	s, err := Open(t.TempDir(), h, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	p.ID, p.Name, p.Template = "office", "Office", tmpl
	if _, err := s.Save(p, true); err != nil {
		t.Fatal(err)
	}
	return s, h, &now
}

func look(s *Service, n int) {
	for range n {
		s.Look(context.Background())
	}
}

func TestFreshPool(t *testing.T) {
	s, h, now := bench(t, Pool{Kind: Fresh, Max: 3, Ready: 1, IdleMinutes: 30})
	look(s, 3)
	if d := s.Pools()[0].Desktops; len(d) != 1 || d[0].Name != "office-1" {
		t.Fatalf("one waits: %+v", d)
	}
	ann, err := s.Claim(t.Context(), "office", "ann")
	if err != nil || ann.Name != "office-1" {
		t.Fatal(ann, err)
	}
	if again, _ := s.Claim(t.Context(), "office", "ann"); again.UUID != ann.UUID {
		t.Error("the same person gets the same desktop")
	}
	look(s, 1)
	bob, err := s.Claim(t.Context(), "office", "bob")
	if err != nil || bob.UUID == ann.UUID {
		t.Fatal(bob, err)
	}
	if _, err := s.Claim(t.Context(), "office", "cy"); err != nil { // none waits: made now
		t.Fatal(err)
	}
	if _, err := s.Claim(t.Context(), "office", "dan"); !errors.Is(err, ErrBusy) {
		t.Errorf("full: %v", err)
	}
	if err := s.Release(ann.UUID, "bob"); !errors.Is(err, ErrNotFound) {
		t.Errorf("somebody else's: %v", err)
	}

	// An open screen keeps a desktop, a closed one only for half an hour.
	closed := s.Opened(ann.UUID)
	*now = now.Add(time.Hour)
	look(s, 1)
	if len(s.Of("ann")) != 1 || len(s.Of("bob")) != 0 || !slices.Contains(h.deleted, bob.UUID) {
		t.Errorf("ann %v, bob %v, deleted %v", s.Of("ann"), s.Of("bob"), h.deleted)
	}
	closed()
	*now = now.Add(29 * time.Minute)
	if look(s, 1); len(s.Of("ann")) != 1 {
		t.Error("closed for 29 minutes")
	}
	h.set(ann.UUID, false) // shut down inside: over
	if look(s, 1); len(s.Of("ann")) != 0 {
		t.Error("shut down by its user")
	}
}

func TestPersonalPool(t *testing.T) {
	s, h, now := bench(t, Pool{Kind: Personal, Max: 2, Ready: 0, IdleMinutes: 30})
	ann, err := s.Claim(t.Context(), "office", "ann")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	look(s, 2)
	if m := h.ms[len(h.ms)-1]; !m.Off || len(h.deleted) != 0 {
		t.Errorf("idle: shut down, not deleted: %+v %v", m, h.deleted)
	}
	if got, err := s.Claim(t.Context(), "office", "ann"); err != nil || got.UUID != ann.UUID || !h.ms[len(h.ms)-1].Running {
		t.Error("starts again when its user comes back", got, err)
	}
	if err := s.Release(ann.UUID, "ann"); !errors.Is(err, ErrBusy) {
		t.Errorf("its user cannot delete it: %v", err)
	}
	p, _ := s.Pool("office")
	p.Kind = Fresh
	if _, err := s.Save(p, false); !errors.Is(err, ErrBusy) {
		t.Errorf("a change of kind would delete it: %v", err)
	}
	if err := s.Release(ann.UUID, ""); err != nil {
		t.Fatal(err)
	}
	if look(s, 1); len(s.Of("ann")) != 0 || !slices.Contains(h.deleted, ann.UUID) {
		t.Error("an admin takes it back")
	}
}

// A new template replaces desktops nobody has, and only those.
func TestNewTemplate(t *testing.T) {
	s, h, _ := bench(t, Pool{Kind: Personal, Max: 3, Ready: 1})
	ann, _ := s.Claim(t.Context(), "office", "ann")
	look(s, 1)
	p, _ := s.Pool("office")
	p.Template = tmpl2
	if _, err := s.Save(p, false); err != nil {
		t.Fatal(err)
	}
	look(s, 2)
	for _, d := range s.Pools()[0].Desktops {
		if want := map[bool]string{true: tmpl, false: tmpl2}[d.User == "ann"]; d.Template != want {
			t.Errorf("%+v", d)
		}
	}
	if slices.Contains(h.deleted, ann.UUID) || len(h.deleted) != 1 {
		t.Errorf("deleted %v", h.deleted)
	}
}

// Nothing but the pool's own machines is ever deleted.
func TestDeletePool(t *testing.T) {
	s, h, _ := bench(t, Pool{Kind: Fresh, Max: 3, Ready: 2})
	look(s, 2)
	if err := s.Delete(t.Context(), "office", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if len(h.ms) != 3 || len(s.Pools()) != 0 || len(s.doc.Get().Desktops) != 0 {
		t.Errorf("left: %+v", h.ms)
	}
}

// What was half made when VirtoMir stopped goes, a machine of the same name made by hand stays.
func TestResume(t *testing.T) {
	s, h, _ := bench(t, Pool{Kind: Fresh, Max: 3})
	if err := s.change(func(st *state) error {
		st.Desktops = append(st.Desktops, Desktop{Pool: "office", Name: "office-1", Template: tmpl}, Desktop{Pool: "office", Name: "office-2", Template: tmpl})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.ms = append(h.ms, Machine{UUID: "half", Name: "office-1", LinkedFrom: tmpl}, Machine{UUID: "byhand", Name: "office-2"})
	s.resume()
	if !slices.Equal(h.deleted, []string{"half"}) || len(s.doc.Get().Desktops) != 0 {
		t.Errorf("deleted %v, left %v", h.deleted, s.doc.Get().Desktops)
	}
}

func TestFailure(t *testing.T) {
	s, h, now := bench(t, Pool{Kind: Fresh, Max: 3, Ready: 1})
	h.fail = errors.New("no space")
	look(s, 1)
	if p := s.Pools()[0]; p.Problem != "no space" || len(p.Desktops) != 0 {
		t.Errorf("%+v", p)
	}
	h.fail = nil
	if look(s, 1); len(s.Pools()[0].Desktops) != 0 {
		t.Error("waits before it tries again")
	}
	*now = now.Add(again)
	if look(s, 1); len(s.Pools()[0].Desktops) != 1 || s.Pools()[0].Problem != "" {
		t.Error("tries again")
	}
}

func TestSaveChecks(t *testing.T) {
	s, _, _ := bench(t, Pool{Kind: Fresh, Max: 1})
	ok := Pool{ID: "lab", Name: "Lab", Kind: Fresh, Template: tmpl, Max: 2}
	for name, change := range map[string]func(*Pool){
		"name":         func(p *Pool) { p.ID = "Lab 1" },
		"no template":  func(p *Pool) { p.Template = "zzzz" },
		"not one":      func(p *Pool) { p.Template = "cccc" },
		"ready":        func(p *Pool) { p.Ready = 3 },
		"memory":       func(p *Pool) { p.Max = 9 },
		"idle minutes": func(p *Pool) { p.IdleMinutes = 1 },
	} {
		p := ok
		change(&p)
		if _, err := s.Save(p, true); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Save(ok, true); err != nil {
		t.Error(err)
	}
	if _, err := s.Save(ok, true); !errors.Is(err, ErrBusy) {
		t.Errorf("twice: %v", err)
	}
}
