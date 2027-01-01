package journal

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readySettings(copyTo string) Settings {
	s := Settings{Mode: Ready, Pool: "second", KeepHours: 1, MaxGiB: 1, IntervalSeconds: 10, Enabled: true}
	if copyTo != "" {
		s.CopyTo, s.CopyPool = copyTo, "second"
	}
	return s
}

// The machine goes on elsewhere with a memory and the disks of the same moment.
func TestReadyToRunOnElsewhere(t *testing.T) {
	f, g := newFake(t), newFake(t)
	f.disks, g.disks = f.disks[:1], nil
	state := t.TempDir()
	b, _, _ := startManager(t, g, filepath.Join(state, "b"), "host-b")
	a, _, stopA := startManager(t, f, filepath.Join(state, "a"), "host-a")
	hosts := &twoHosts{to: b, cut: 1500 << 10} // the first copy breaks within the memory
	a.Members = hosts
	for i := range byte(5) {
		f.guest(0, int64(i)*8192, fill(i+1, 4096))
		_, err := a.Put(fakeUUID, readySettings("b")) // one state at once
		must(t, err)
		eventually(t, "a state with memory", func() bool {
			x, _ := a.Get(fakeUUID)
			return x.State == StateBetween && len(x.Timeline.Spans) == int(i)+1 && !x.Timeline.Memory.IsZero() &&
				x.Timeline.Memory.Equal(x.Timeline.Spans[i].From)
		})
	}
	a.mu.Lock()
	j := a.ps[fakeUUID].gens[0].j
	a.mu.Unlock()
	if files, _ := filepath.Glob(filepath.Join(j.dir, "memory-*")); len(files) != keepMemories {
		t.Error("memories kept:", files)
	}
	want, _ := j.newestMemory()
	eventually(t, "the memory is there", func() bool {
		hosts.mu.Lock()
		defer hosts.mu.Unlock()
		return hosts.last.Memory == want.Seq
	})
	stopA()
	if f.captured {
		t.Error("the machine still writes into an extra image")
	}
	if _, err := b.RunOn(t.Context(), fakeUUID, "second", func(string) {}); !errors.Is(err, ErrNotFound) {
		t.Error("before it was taken over:", err)
	}
	must(t, b.TakeOver(t.Context(), "second", fakeUUID))
	_, err := b.RunOn(t.Context(), fakeUUID, "second", func(string) {})
	// The made-up host knows every machine with that number, also one it has not made.
	if !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	g.gone = true
	_, err = b.RunOn(t.Context(), fakeUUID, "second", func(string) {})
	must(t, err)
	if disk := g.made["db"][0]; !bytes.Equal(disk, g.memory) || !bytes.Equal(disk, f.disks[0]) {
		t.Fatal("memory and disk are not of one moment")
	}
}

func TestReadyAfterAFailure(t *testing.T) {
	f := newFake(t)
	f.disks = f.disks[:1]
	m, _, _ := startManager(t, f, filepath.Join(t.TempDir(), "j"), "host-a")
	_, err := m.Put(fakeUUID, readySettings(""))
	must(t, err)
	waitState(t, m, StateBetween)
	f.mu.Lock()
	f.refuse = errors.New("no room")
	f.mu.Unlock()
	_, err = m.Put(fakeUUID, readySettings(""))
	must(t, err)
	waitState(t, m, StateWaiting)
	f.mu.Lock()
	if f.captured {
		t.Error("left in an extra image")
	}
	f.refuse = nil
	f.mu.Unlock()
	f.guest(0, 4096, fill(9, 4096))
	waitState(t, m, StateBetween)
	x, _ := m.Get(fakeUUID)
	_, _, err = m.MakeMachine(t.Context(), fakeUUID, time.Time{}, NewMachine{Name: "x"}, func(string) {})
	must(t, err)
	if !bytes.Equal(f.made["x"][0], f.disks[0]) || x.Timeline.MemoryBytes == 0 {
		t.Fatal("not the last state")
	}
	// What a crash left is gone when the journal is opened again.
	m.mu.Lock()
	g := m.ps[fakeUUID].gens[0]
	m.mu.Unlock()
	must(t, m.Remove(fakeUUID, false))
	stray := filepath.Join(g.dir, "memory-abc.sav.part")
	must(t, os.WriteFile(stray, nil, 0o600))
	j, err := Open(g.dir, m.Options)
	must(t, err)
	defer j.Close()
	if _, err := os.Stat(stray); !errors.Is(err, os.ErrNotExist) {
		t.Error("half a memory stays:", err)
	}
	if _, ok := j.newestMemory(); !ok {
		t.Error("the memory is forgotten")
	}
}
