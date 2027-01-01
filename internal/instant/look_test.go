package instant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

func TestLook(t *testing.T) {
	f, dir := newFake(), t.TempDir()
	f.backups = []virt.Backup{{ID: "db/1", Domain: "db", DomainUUID: "d"}}
	s := open(t, f, dir)
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	asked := 0
	find := func(context.Context, string, func(string)) (Inside, error) {
		asked++
		s.reconcile() // while it comes up nobody throws it away
		return Inside{Databases: []Found{{Engine: "mysql", Databases: []FoundDatabase{{Name: "shop"}}}}}, nil
	}
	id, err := s.Look(t.Context(), "db/1", "ayse", find, quiet)
	if err != nil || len(s.Looks()) != 1 || len(s.Sessions()) != 0 {
		t.Fatalf("%v, looks %v sessions %v", err, s.Looks(), s.Sessions())
	}
	if sp := f.specs[0]; sp.Network != virt.InstantOff || !sp.Throwaway {
		t.Errorf("started as %+v", sp)
	}
	if again, err := s.Look(t.Context(), "db/1", "ali", find, quiet); err != nil || again != id || asked != 1 {
		t.Errorf("the same backup twice: %s %v, asked %d times", again, err, asked)
	}
	if s.Move(t.Context(), id, quiet) == nil {
		t.Error("it moved into a pool")
	}

	// Somebody reads for two hours; the hour counts from the end of that.
	_, done, err := s.OpenLook(id)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	s.reconcile()
	if len(f.machines) != 1 {
		t.Fatal("thrown away under a reader")
	}
	done()
	now = now.Add(59 * time.Minute)
	s.reconcile()
	if len(f.machines) != 1 {
		t.Error("thrown away too early")
	}
	now = now.Add(2 * time.Minute)
	s.reconcile()
	if len(f.machines) != 0 || len(s.Looks()) != 0 || len(f.holds) != 0 {
		t.Errorf("left: %v %v %v", f.machines, s.Looks(), f.holds)
	}
	if _, _, err := s.OpenLook(id); !errors.Is(err, ErrNotFound) {
		t.Errorf("after the end: %v", err)
	}

	// What goes wrong leaves nothing behind.
	for name, x := range map[string]func() (string, error){
		"cannot look": func() (string, error) {
			return s.Look(t.Context(), "db/1", "ayse", func(context.Context, string, func(string)) (Inside, error) { return Inside{}, errors.New("no") }, quiet)
		},
		"no agent": func() (string, error) {
			f.noAgent = true
			s.every, s.now = time.Millisecond, func() time.Time { now = now.Add(time.Minute); return now }
			return s.Look(t.Context(), "db/1", "ayse", find, quiet)
		},
		"no backup": func() (string, error) { return s.Look(t.Context(), "db/9", "ayse", find, quiet) },
	} {
		if _, err := x(); err == nil || len(f.machines) != 0 || len(f.holds) != 0 {
			t.Errorf("%s: %v, left %v %v", name, err, f.machines, f.holds)
		}
	}

	// VirtoMir stopped while the system came up: the machine is thrown away at the next start.
	f.noAgent = false
	m := virt.InstantMachine{UUID: "u-left", Name: "left", Backup: "db/1"}
	f.machines["u-left"] = virt.InstantState{Running: true, Reads: true}
	_ = s.change(func(st *state) {
		st.Sessions = append(st.Sessions, Session{ID: "left", Purpose: forLook, State: Running, Machine: m})
	})
	open(t, f, dir).reconcile()
	if len(f.machines) != 0 {
		t.Error("an interrupted one stays")
	}
}
