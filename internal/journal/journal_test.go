package journal

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// reference is what the disks must read as, with copies at chosen moments.
type reference struct {
	disks [][]byte
	saved []moment
}

type moment struct {
	at    time.Time
	disks [][]byte
}

func (r *reference) save(at time.Time) {
	m := moment{at: at}
	for _, d := range r.disks {
		m.disks = append(m.disks, bytes.Clone(d))
	}
	r.saved = append(r.saved, m)
}

// clock is read by the writer while the test moves it.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var testDisks = []Disk{{"vda", 9 << 20}, {"vdb", 5<<20 + 512}}

func testOptions(c *clock) Options {
	return Options{Keep: 1000 * time.Hour, MaxBytes: 1 << 40, SegmentBytes: 1 << 20, SyncEvery: time.Hour, now: c.now}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func same(t *testing.T, j *Journal, at time.Time, want [][]byte) {
	t.Helper()
	m, err := j.At(at.Add(time.Microsecond)) // a write of several records takes some nanoseconds
	must(t, err)
	v, err := j.View(m.Seq)
	must(t, err)
	defer v.Close()
	for i, w := range want {
		got := make([]byte, len(w))
		_, err := v.ReadDisk(i, got, 0)
		must(t, err)
		walked := make([]byte, len(w))
		must(t, v.Walk(context.Background(), i, func(off int64, p []byte) error { copy(walked[off:], p); return nil }))
		for _, g := range [][]byte{got, walked} {
			if !bytes.Equal(g, w) {
				k := 0
				for g[k] == w[k] {
					k++
				}
				t.Fatalf("disk %d at %s differs from byte %d", i, at, k)
			}
		}
	}
}

func noise(rng *rand.Rand, p []byte) {
	for i := 0; i+8 <= len(p); i += 8 {
		binary.LittleEndian.PutUint64(p[i:], rng.Uint64())
	}
}

func change(t *testing.T, rng *rand.Rand, c *clock, r *Run, ref *reference) {
	t.Helper()
	d := rng.IntN(len(ref.disks))
	size := len(ref.disks[d])
	n := min(size, []int{512, 4096, 65536, 1 << 20, 5 << 20}[min(4, rng.IntN(40)/8)])
	n -= rng.IntN(n/2+1) / 512 * 512
	off := rng.IntN((size-n)/512+1) * 512
	c.add(time.Duration(1+rng.IntN(1000)) * time.Millisecond)
	if rng.IntN(6) == 0 {
		clear(ref.disks[d][off : off+n])
		must(t, r.Zero(c.t, d, int64(off), int64(n)))
		return
	}
	p := make([]byte, n)
	noise(rng, p)
	copy(ref.disks[d][off:], p)
	must(t, r.Write(c.t, d, int64(off), p))
}

func resend(t *testing.T, c *clock, r *Run, ref *reference) {
	t.Helper()
	for d, b := range ref.disks {
		for off := 0; off < len(b); off += 1 << 20 {
			must(t, r.Write(c.t, d, int64(off), bytes.Clone(b[off:min(len(b), off+1<<20)])))
		}
	}
}

func TestJournalAgainstReference(t *testing.T) {
	for seed := range uint64(4) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 7))
			c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			dir := t.TempDir()
			j, err := Create(dir, testDisks, testOptions(c))
			must(t, err)
			ref := &reference{disks: [][]byte{make([]byte, testDisks[0].Size), make([]byte, testDisks[1].Size)}}
			for round := range 5 {
				r, err := j.Begin(true)
				must(t, err)
				if r.Fresh() != (round == 0) {
					t.Fatal("fresh in round", round)
				}
				before := j.Status().LogBytes
				resend(t, c, r, ref)
				if round > 0 {
					must(t, j.flush())
					if grown := j.Status().LogBytes - before; grown > 4096 {
						t.Fatalf("sending the same blocks again added %d bytes", grown)
					}
				}
				change(t, rng, c, r, ref) // the machine goes on meanwhile
				c.add(time.Second)
				must(t, r.Ready(c.t))
				c.add(time.Second)
				for i := range 60 {
					change(t, rng, c, r, ref)
					if i%7 == 0 {
						ref.save(c.t)
					}
				}
				ref.save(c.t)
				switch round % 3 {
				case 0:
					must(t, j.Close())
					j, err = Open(dir, testOptions(c))
					must(t, err)
				case 1:
					r.Lost("the machine was shut down")
				case 2: // no goodbye: a second journal on a copy of the files
					must(t, j.flush())
					next := t.TempDir()
					must(t, os.CopyFS(next, os.DirFS(dir)))
					_ = j.Close()
					dir = next
					j, err = Open(dir, testOptions(c))
					must(t, err)
				}
				for _, m := range ref.saved {
					if rng.IntN(3) == 0 {
						same(t, j, m.at, m.disks)
					}
				}
				c.add(time.Minute)
				last := ref.saved[len(ref.saved)-1]
				same(t, j, c.t, last.disks) // in the gap: the newest whole state
			}
			// Shorter: the oldest moments go, the others stay as they were.
			middle := ref.saved[len(ref.saved)/2]
			j.SetLimits(c.t.Sub(middle.at), 1<<40, 0)
			must(t, j.Roll())
			if _, err := j.At(ref.saved[0].at); !errors.Is(err, ErrNoMoment) {
				t.Fatal("the oldest moment is still there:", err)
			}
			check := func() {
				for _, m := range ref.saved[len(ref.saved)/2:] {
					same(t, j, m.at, m.disks)
				}
			}
			check()
			must(t, j.Close())
			j, err = Open(dir, testOptions(c))
			must(t, err)
			check()
			j.SetLimits(1000*time.Hour, 1, 0)
			must(t, j.Roll())
			same(t, j, c.t, ref.saved[len(ref.saved)-1].disks)
			if n := len(j.segs); n != 1 {
				t.Fatal(n, "segments are left")
			}
			must(t, j.Close())
		})
	}
}

// Cutting the log anywhere leaves the state after the last whole record.
func TestTornTail(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	opt := testOptions(c)
	opt.SegmentBytes = 1 << 40
	disks := []Disk{{"vda", 1 << 20}}
	j, err := Create(dir, disks, opt)
	must(t, err)
	r, err := j.Begin(true)
	must(t, err)
	must(t, r.Ready(c.t))
	state := make([]byte, 1<<20)
	must(t, j.flush())
	type step struct {
		size  int64
		state []byte
	}
	steps := []step{{j.segs[0].size, bytes.Clone(state)}}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 40 {
		c.add(time.Second)
		p := make([]byte, 512*(1+rng.IntN(16)))
		noise(rng, p)
		off := rng.IntN((len(state)-len(p))/512) * 512
		copy(state[off:], p)
		must(t, r.Write(c.t, 0, int64(off), p))
		must(t, j.flush())
		steps = append(steps, step{j.segs[0].size, bytes.Clone(state)})
	}
	whole := t.TempDir()
	must(t, os.CopyFS(whole, os.DirFS(dir)))
	must(t, j.Close())
	seg, _ := filepath.Glob(filepath.Join(whole, "*.seg"))
	raw, err := os.ReadFile(seg[0])
	must(t, err)
	for i := range 60 {
		cut := steps[0].size + rng.Int64N(int64(len(raw))-steps[0].size)
		b := bytes.Clone(raw)
		if i%2 == 0 {
			b = b[:cut]
		} else {
			b[cut] ^= 0x40 // or a page that never reached the disk
		}
		must(t, os.WriteFile(seg[0], b, 0o600))
		d := t.TempDir()
		must(t, os.CopyFS(d, os.DirFS(whole)))
		j, err := Open(d, opt)
		must(t, err)
		want := steps[0]
		for _, s := range steps {
			if s.size <= cut {
				want = s
			}
		}
		same(t, j, c.t.Add(time.Hour), [][]byte{want.state})
		// And it goes on from there.
		r, err := j.Begin(true)
		must(t, err)
		must(t, r.Write(c.t, 0, 0, bytes.Clone(state)))
		must(t, r.Ready(c.t.Add(time.Hour)))
		same(t, j, c.t.Add(2*time.Hour), [][]byte{state})
		must(t, j.Close())
	}
}

// A crash while the oldest segment moves into the base: the move is done again.
func TestCrashWhileRolling(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	j, err := Create(dir, testDisks, testOptions(c))
	must(t, err)
	ref := &reference{disks: [][]byte{make([]byte, testDisks[0].Size), make([]byte, testDisks[1].Size)}}
	r, err := j.Begin(true)
	must(t, err)
	must(t, r.Ready(c.t))
	rng := rand.New(rand.NewPCG(3, 4))
	for range 80 {
		change(t, rng, c, r, ref)
		ref.save(c.t)
	}
	must(t, j.Close())
	j.meta.RollTo = j.segs[0].last
	must(t, j.save())
	f, err := os.OpenFile(j.basePath(testDisks[0]), os.O_RDWR, 0)
	must(t, err)
	must(t, eachHeader(must2(j.headersOf(j.segs[0])), func(h header, _ int64) error {
		if h.kind == recData && h.disk == 0 { // half of it was written, with garbage at the end
			_, err := f.WriteAt(bytes.Repeat([]byte{0xee}, int(h.n)), h.off)
			return err
		}
		return nil
	}))
	must(t, f.Close())
	end := time.Unix(0, j.segs[0].lastTS)
	j, err = Open(dir, testOptions(c))
	must(t, err)
	defer j.Close()
	if j.meta.Horizon != j.meta.RollTo {
		t.Fatal("the move was not finished")
	}
	for _, m := range ref.saved {
		if m.at.After(end) {
			same(t, j, m.at, m.disks)
		}
	}
}

func must2[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestOpenViewHoldsTheBase(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	j, err := Create(t.TempDir(), testDisks, testOptions(c))
	must(t, err)
	defer j.Close()
	ref := &reference{disks: [][]byte{make([]byte, testDisks[0].Size), make([]byte, testDisks[1].Size)}}
	r, err := j.Begin(true)
	must(t, err)
	must(t, r.Ready(c.t))
	rng := rand.New(rand.NewPCG(5, 6))
	for range 20 {
		change(t, rng, c, r, ref)
	}
	early := bytes.Clone(ref.disks[0])
	v, err := j.View(must2(j.At(c.t)).Seq)
	must(t, err)
	for range 80 {
		change(t, rng, c, r, ref)
	}
	must(t, j.flush())
	j.SetLimits(time.Nanosecond, 1, 0)
	must(t, j.Roll())
	got := make([]byte, len(early))
	_, err = v.ReadDisk(0, got, 0)
	must(t, err)
	if !bytes.Equal(got, early) {
		t.Fatal("an open view changed")
	}
	must(t, v.Close())
	must(t, j.Roll())
	if len(j.segs) != 1 {
		t.Fatal("closing the view did not let the journal go on")
	}
	same(t, j, c.t, ref.disks)
}

func TestBookmarksAndPoints(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	j, err := Create(dir, []Disk{{"vda", 1 << 20}}, testOptions(c))
	must(t, err)
	if _, err := j.Bookmark("too early"); !errors.Is(err, ErrNoMoment) {
		t.Fatal(err)
	}
	block := func(b byte) []byte { return bytes.Repeat([]byte{b}, 4096) }
	var at []time.Time
	for i := range byte(4) {
		r, err := j.Begin(false)
		must(t, err)
		must(t, r.Define(fmt.Sprintf("<domain>%d</domain>", i)))
		must(t, r.Write(c.t, 0, 4096*int64(i), block(i+1)))
		at = append(at, c.t)
		must(t, r.Point(c.t))
		c.add(time.Minute)
	}
	b, err := j.Bookmark("before the update")
	must(t, err)
	if !b.At.Equal(at[3]) {
		t.Fatal("a bookmark between points names the point:", b.At)
	}
	must(t, j.Close())
	j, err = Open(dir, testOptions(c))
	must(t, err)
	defer j.Close()
	m, err := j.At(at[1].Add(30 * time.Second))
	must(t, err)
	if !m.At.Equal(at[1]) {
		t.Fatal(m)
	}
	want := make([]byte, 1<<20)
	copy(want, slices.Concat(block(1), block(2)))
	same(t, j, at[1].Add(time.Second), [][]byte{want})
	if x, _ := j.Definition(m.Seq); x != "<domain>1</domain>" {
		t.Fatal(x)
	}
	if s := j.Status(); len(s.Bookmarks) != 1 || len(s.Spans) != 4 || !s.Spans[0].Point {
		t.Fatalf("%+v", s)
	}
}

// When the storage is too slow the run ends quickly and nothing after the lost write is kept.
func TestOverloadLetsGo(t *testing.T) {
	c := &clock{t: time.Now()}
	opt := testOptions(c)
	opt.QueueBytes, opt.Stall = 64<<10, 20*time.Millisecond
	j, err := Create(t.TempDir(), testDisks, opt)
	must(t, err)
	defer j.Close()
	r, err := j.Begin(true)
	must(t, err)
	must(t, r.Ready(c.t))
	must(t, r.Write(c.t, 0, 0, bytes.Repeat([]byte{1}, 4096)))
	must(t, j.flush())
	j.mu.Lock() // the storage hangs
	j.queued = opt.QueueBytes
	j.mu.Unlock()
	start := time.Now()
	err = r.Write(c.t, 0, 4096, bytes.Repeat([]byte{2}, 60<<10))
	if !errors.Is(err, ErrOverload) || time.Since(start) > 2*time.Second {
		t.Fatal(err, time.Since(start))
	}
	if err := r.Write(c.t, 1, 0, make([]byte, 512)); err == nil {
		t.Fatal("a write after the lost one was taken")
	}
	<-r.Ended()
	want := make([]byte, testDisks[0].Size)
	copy(want, bytes.Repeat([]byte{1}, 4096))
	same(t, j, c.t.Add(time.Hour), [][]byte{want})
}
