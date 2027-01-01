package journal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// twoHosts carries copies to another manager in the same process.
type twoHosts struct {
	mu    sync.Mutex
	to    *Manager
	cut   int64 // the next stream breaks after that many bytes
	down  bool
	sent  int64
	whole int // streams that began with a base
	last  CopyState
}

var errCut = errors.New("the line is cut")

func (h *twoHosts) manager() (*Manager, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return nil, errCut
	}
	return h.to, nil
}

func (h *twoHosts) CopyState(_ context.Context, _, uuid, pool string) (CopyState, error) {
	m, err := h.manager()
	if err != nil {
		return CopyState{}, err
	}
	return m.CopyHere(pool, uuid)
}

func (h *twoHosts) DropCopy(ctx context.Context, _, uuid, pool string) error {
	return h.to.DeleteCopy(ctx, pool, uuid, true)
}

func (h *twoHosts) SendCopy(ctx context.Context, _, uuid, pool string, write func(io.Writer) error) (CopyState, error) {
	m, err := h.manager()
	if err != nil {
		return CopyState{}, err
	}
	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(write(&cutter{w: pw, h: h})) }()
	st, err := m.TakeCopy(ctx, pool, uuid, func(ctx context.Context) io.Reader {
		context.AfterFunc(ctx, func() { _ = pr.CloseWithError(context.Canceled) })
		return pr
	})
	_ = pr.Close()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.last = st
	}
	return st, err
}

type cutter struct {
	w     io.Writer
	h     *twoHosts
	begun bool
}

func (c *cutter) Write(p []byte) (int, error) {
	c.h.mu.Lock()
	if !c.begun && bytes.Contains(p[:min(len(p), 4096)], []byte(`"everything":true`)) {
		c.h.whole++
	}
	c.begun = true
	c.h.sent += int64(len(p))
	n := len(p)
	cut := false
	if c.h.cut > 0 {
		if int64(n) >= c.h.cut {
			n, cut = int(c.h.cut), true
			c.h.cut = 0
		} else {
			c.h.cut -= int64(n)
		}
	}
	c.h.mu.Unlock()
	if k, err := c.w.Write(p[:n]); err != nil || cut {
		return k, errors.Join(err, errCut)
	}
	return n, nil
}

func copying(pool string) Settings {
	return Settings{Mode: Continuous, Pool: pool, KeepHours: 1, MaxGiB: 1, Enabled: true, CopyTo: "b", CopyPool: "second"}
}

func copied(t *testing.T, a *Manager, h *twoHosts) {
	t.Helper()
	a.mu.Lock()
	g := a.ps[fakeUUID].gens
	j := g[len(g)-1].j
	a.mu.Unlock()
	eventually(t, "the copy has everything", func() bool {
		h.mu.Lock()
		st := h.last
		h.mu.Unlock()
		j.mu.Lock()
		defer j.mu.Unlock()
		return st.Journal == j.meta.ID && st.Seq == j.seq && j.unsaved.IsZero()
	})
}

func TestCopyOnAnotherHost(t *testing.T) {
	f, g := newFake(t), newFake(t)
	g.disks = nil
	state := t.TempDir()
	b, _, stopB := startManager(t, g, filepath.Join(state, "b"), "host-b")
	a, _, stopA := startManager(t, f, filepath.Join(state, "a"), "host-a")
	hosts := &twoHosts{to: b}
	a.Members = hosts
	hosts.cut = 700 << 10 // the first copy breaks once
	rng := rand.New(rand.NewPCG(5, 7))
	noise(rng, f.disks[0])
	if _, err := a.Put(fakeUUID, copying("second")); err != nil {
		t.Fatal(err)
	}
	waitState(t, a, StateLive)
	type moment struct {
		at   time.Time
		want [][]byte
	}
	var moments []moment
	write := func(n int) {
		for range n {
			p := make([]byte, 512*(1+rng.IntN(20)))
			noise(rng, p)
			f.guest(rng.IntN(2), int64(rng.IntN(1<<20-len(p)))&^511, p)
		}
		time.Sleep(time.Millisecond)
		moments = append(moments, moment{time.Now(), [][]byte{bytes.Clone(f.disks[0]), bytes.Clone(f.disks[1])}})
		time.Sleep(time.Millisecond)
	}
	write(20)
	copied(t, a, hosts)
	for i := range 12 { // breaks anywhere, also in the middle of a record
		hosts.mu.Lock()
		hosts.cut = int64(1 + rng.IntN(60<<10))
		hosts.down = i%4 == 3
		hosts.mu.Unlock()
		write(15)
		hosts.mu.Lock()
		hosts.down = false
		hosts.mu.Unlock()
	}
	mark, err := a.Bookmark(fakeUUID, "before the update", time.Time{})
	must(t, err)
	// The machine's host restarts: a break in the journal, none in the copy.
	stopA()
	a, _, stopA = startManager(t, f, filepath.Join(state, "a"), "host-a")
	a.mu.Lock()
	a.Members = hosts
	a.startCopy(a.ps[fakeUUID])
	a.mu.Unlock()
	waitState(t, a, StateLive)
	write(10)
	// The other one restarts.
	hosts.mu.Lock()
	hosts.down = true
	hosts.mu.Unlock()
	stopB()
	write(10)
	b, _, _ = startManager(t, g, filepath.Join(state, "b"), "host-b")
	hosts.mu.Lock()
	hosts.to, hosts.down = b, false
	hosts.mu.Unlock()
	copied(t, a, hosts)
	if hosts.whole > 2 {
		t.Errorf("the disks were sent %d times", hosts.whole)
	}
	// While the first host lives, nothing is taken over and nothing deleted.
	if l, err := b.Foreign(); err != nil || len(l) != 1 || !l[0].Copy || !l[0].Complete || l[0].Host != "host-a" {
		t.Fatal(l, err)
	}
	if err := b.TakeOver(t.Context(), "second", fakeUUID); !errors.Is(err, ErrRefused) {
		t.Fatal("taken from a living host:", err)
	}
	if err := b.DeleteCopy(t.Context(), "second", fakeUUID, false); !errors.Is(err, ErrRefused) {
		t.Fatal("deleted under a living host:", err)
	}
	stopA()
	must(t, b.TakeOver(t.Context(), "second", fakeUUID))
	if i, err := b.Get(fakeUUID); err != nil || len(i.Timeline.Bookmarks) != 1 || i.Timeline.Bookmarks[0].ID != mark.ID {
		t.Error("the bookmark is not in the copy", i.Timeline.Bookmarks, err)
	}
	for i, x := range moments {
		name := "m" + string(rune('a'+i))
		_, _, err := b.MakeMachine(t.Context(), fakeUUID, x.at, NewMachine{Name: name}, func(string) {})
		must(t, err)
		for d := range x.want {
			if !bytes.Equal(g.made[name][d], x.want[d]) {
				t.Errorf("moment %d of %d, disk %d is not what it was", i, len(moments), d)
			}
		}
	}
	// The first host comes back: its copy is refused and its own journal goes on.
	a, _, _ = startManager(t, f, filepath.Join(state, "a"), "host-a")
	a.mu.Lock()
	a.Members = hosts
	a.startCopy(a.ps[fakeUUID])
	a.mu.Unlock()
	waitState(t, a, StateLive)
	eventually(t, "the refusal is shown", func() bool {
		i, err := a.Get(fakeUUID)
		return err == nil && i.Copy != nil && i.Copy.State == "broken" && strings.Contains(i.Copy.Error, "taken over")
	})
}

func TestCopyBehindTheHorizonBeginsAgain(t *testing.T) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	o := testOptions(c)
	o.Keep, o.SegmentBytes = time.Minute, 4096
	src, err := Create(filepath.Join(t.TempDir(), "s"), []Disk{{"vda", 1 << 20}}, o)
	must(t, err)
	defer src.Close()
	r, err := src.Begin(true)
	must(t, err)
	must(t, r.Write(c.now(), 0, 0, fill(1, 4096)))
	must(t, r.Ready(c.now()))
	must(t, src.Sync())
	first := src.copyState()
	for i := range 40 {
		c.add(10 * time.Second)
		must(t, r.Write(c.now(), 0, int64(i)*4096, fill(byte(i+2), 4096)))
		must(t, src.flush())
	}
	must(t, src.Sync())
	must(t, src.Roll())
	if src.has(first.Seq, first.TS) {
		t.Fatal("the journal still goes back to the start; the test shows nothing")
	}
	var out bytes.Buffer
	must(t, shipment{j: src, name: "g20270101000000", to: first}.write(t.Context(), &out))
	var dst *Journal
	must(t, take(t.Context(), &out, func(x hello) (*Journal, error) {
		if !x.Everything {
			t.Error("the base is missing")
		}
		dst, err = createCopy(filepath.Join(t.TempDir(), "p", "j", "u", x.Name), x.Journal, x.Disks, o)
		return dst, err
	}, func() {}))
	defer dst.Close()
	s, d := src.copyState(), dst.copyState()
	if s.Seq != d.Seq || s.TS != d.TS {
		t.Fatal(s, d)
	}
	want, got := readAll(t, src, s.Seq), readAll(t, dst, d.Seq)
	if !bytes.Equal(want, got) {
		t.Fatal("the copy differs")
	}
	if a, b := src.Status().Spans, dst.Status().Spans; len(a) != len(b) || !a[0].From.Equal(b[0].From) {
		t.Fatal(a, b)
	}
}

func readAll(t *testing.T, j *Journal, seq uint64) []byte {
	t.Helper()
	v, err := j.view(seq)
	must(t, err)
	defer v.Close()
	b := make([]byte, j.meta.Disks[0].Size)
	must(t, v.Walk(t.Context(), 0, func(off int64, p []byte) error { copy(b[off:], p); return nil }))
	return b
}

func TestCopyRefusesNonsense(t *testing.T) {
	g := newFake(t)
	b, _, _ := startManager(t, g, filepath.Join(t.TempDir(), "b"), "host-b")
	send := func(h hello, uuid string) error {
		pr, pw := io.Pipe()
		go func() {
			s := sender{w: bufio.NewWriter(pw)}
			_ = errors.Join(s.json(recHello, h), s.w.Flush(), pw.Close())
		}()
		_, err := b.TakeCopy(t.Context(), "second", uuid, func(context.Context) io.Reader { return pr })
		_ = pr.Close()
		return err
	}
	set := copying("x")
	good := hello{From: owner{ID: "other", Host: "a", UUID: fakeUUID, Settings: set}, Journal: strings.Repeat("a", 32), Name: "g20270101000000", Disks: []Disk{{"vda", 1 << 20}}, Everything: true}
	bad := good
	bad.Name = "../../x"
	if err := send(bad, fakeUUID); !errors.Is(err, ErrInvalid) {
		t.Error("a folder outside:", err)
	}
	bad = good
	bad.Disks = []Disk{{"../vda", 1 << 20}}
	if err := send(bad, fakeUUID); err == nil {
		t.Error("a disk outside")
	}
	if err := send(good, "../"+fakeUUID); !errors.Is(err, ErrInvalid) {
		t.Error("another machine:", err)
	}
	// A journal of this storage's own is not overwritten.
	dir := filepath.Join(g.pool, folder, fakeUUID, "g20260101000000")
	must(t, os.MkdirAll(filepath.Dir(dir), 0o700))
	j, err := Create(dir, good.Disks, b.Options)
	must(t, err)
	must(t, j.Close())
	if err := send(good, fakeUUID); !errors.Is(err, ErrRefused) {
		t.Error("over a journal:", err)
	}
}
