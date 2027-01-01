package journal

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

var (
	// ErrNoMoment: the disks were not whole then, or it is not kept any more.
	ErrNoMoment = errors.New("there is no such moment in the journal")
	// ErrOverload: the journal's storage is slower than what the machine writes. The machine is
	// let go rather than slowed down.
	ErrOverload = errors.New("the journal cannot keep up with what the machine writes")
	// ErrDamaged: a part of the journal does not read back as it was written.
	ErrDamaged = errors.New("the journal is damaged")
	// ErrNoSpace: the journal stops before it fills the storage others use too.
	ErrNoSpace = errors.New("the journal's storage is almost full")
	errEnded   = errors.New("this run has ended")
)

// Disk is one disk of a machine.
type Disk struct {
	Target string `json:"target"`
	Size   int64  `json:"sizeBytes"`
}

// Options of a journal; zero values are replaced by the defaults.
type Options struct {
	Keep     time.Duration // how far back one can go
	MaxBytes int64         // of the log; the time kept gets shorter when it is reached
	MinFree  int64         // stop when the file system has less

	SegmentBytes int64
	SegmentAge   time.Duration
	// QueueBytes is the memory for writes that are not in the file yet. When it is full a write
	// waits, at most for Stall, then the machine is let go.
	QueueBytes int64
	Stall      time.Duration
	SyncEvery  time.Duration

	now func() time.Time
}

func (o Options) filled() Options {
	size := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	span := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	span(&o.Keep, 24*time.Hour)
	size(&o.MaxBytes, 50<<30)
	size(&o.SegmentBytes, 64<<20)
	size(&o.QueueBytes, 128<<20)
	span(&o.SegmentAge, 10*time.Minute)
	span(&o.Stall, 250*time.Millisecond)
	span(&o.SyncEvery, time.Second)
	if o.now == nil {
		o.now = time.Now
	}
	return o
}

// Bookmark is a moment with a name.
type Bookmark struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Seq  uint64    `json:"seq"`
	At   time.Time `json:"at"`
}

type definition struct {
	Seq  uint64 `json:"seq"`
	File string `json:"file"`
}

type meta struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Disks   []Disk    `json:"disks"`
	// BaseReady: the first copy is complete. Until then the changes go straight into the base.
	BaseReady bool `json:"baseReady"`
	// Horizon is the record the base stands at. Open: it is a whole state; Point: of that time.
	Horizon   uint64     `json:"horizon"`
	HorizonTS int64      `json:"horizonTs"`
	Open      bool       `json:"open"`
	Point     *time.Time `json:"point,omitempty"`
	// RollTo > Horizon: the base is being moved there; it is done again after a crash.
	RollTo uint64 `json:"rollTo"`
	// Copy: another host writes this journal and sends its records (copy.go).
	Copy        bool         `json:"copy,omitempty"`
	Bookmarks   []Bookmark   `json:"bookmarks,omitempty"`
	Definitions []definition `json:"definitions,omitempty"`
	Memories    []memory     `json:"memories,omitempty"` // ready.go
}

// Span is a stretch of time one can go back to. In a Point span only its one moment is whole.
type Span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Point: a single moment (interval mode). Open: it goes on.
	Point bool `json:"point,omitempty"`
	Open  bool `json:"open,omitempty"`

	fromSeq, toSeq uint64
}

type phase int

const (
	idle    phase = iota
	fresh         // the first copy
	syncing       // comparing after a break
	live
)

type itemKind int

const (
	itWrite itemKind = iota
	itZero
	itBegin
	itReady
	itPoint
	itLost
	itXML
	itBookmark
	itSeal // nothing is added to the files written so far
	itBarrier
	itRecord // of another host's journal, as it is
	itBase   // a part of its base
	itWhole  // its base is complete
)

type item struct {
	kind itemKind
	disk int
	off  int64
	n    int64
	data []byte
	at   time.Time
	text string
	full bool // itBegin: everything is sent again, so compare
	done chan error
	// answer goes to done; unlike an error of apply it does not stop the journal.
	answer error
	mark   *Bookmark
	seq    uint64 // itBarrier: the last record that is in the files
	head   header
	from   horizon
}

func (i *item) size() int64 { return int64(len(i.data)) + 128 }

// Journal is one machine's journal on this host.
type Journal struct {
	dir string
	opt Options

	mu      sync.Mutex
	meta    meta
	bases   []*os.File
	segs    []*segment // oldest first; the last one is written to
	seq     uint64     // last record
	ts      int64
	spans   []Span
	views   map[*View]struct{}
	run     *Run
	phase   phase
	queue   []*item
	queued  int64
	room    chan struct{} // closed when the queue has shrunk
	wake    chan struct{}
	closing bool
	err     error
	failed  chan struct{}
	sent    uint64 // items queued so far
	unsaved time.Time
	// durable survives a power cut, and with it everything up to durableAt.
	durable   uint64
	durableAt time.Time
	// until: what another host sent is whole up to here.
	until time.Time

	// The writer's own.
	cur     *os.File
	curMu   sync.RWMutex // held to write by who replaces cur
	w       *bufio.Writer
	compare *View
	touched []index
	done    chan struct{}
	stop    chan struct{}
	ticked  chan struct{}
	rolling sync.Mutex
}

const metaFile = "journal.json"

func newID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Create makes an empty journal in dir, which must not have one.
func Create(dir string, disks []Disk, opt Options) (*Journal, error) {
	if len(disks) == 0 || len(disks) > 255 {
		return nil, errors.New("a journal needs between 1 and 255 disks")
	}
	for i, d := range disks {
		if d.Size <= 0 || d.Size%512 != 0 || !targetRE.MatchString(d.Target) || slices.ContainsFunc(disks[:i], func(o Disk) bool { return o.Target == d.Target }) {
			return nil, fmt.Errorf("disk %q cannot be journaled", d.Target)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, metaFile)); err == nil {
		return nil, fmt.Errorf("%s has a journal already", dir)
	}
	j := &Journal{dir: dir, opt: opt.filled(), meta: meta{Version: 1, ID: newID(16), Created: time.Now().UTC(), Disks: disks}}
	if err := j.save(); err != nil {
		return nil, err
	}
	return j.start()
}

// Open opens a journal and repairs what a crash left: a torn end is cut off, a move of the base
// that was under way is done again.
func Open(dir string, opt Options) (*Journal, error) {
	b, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		return nil, err
	}
	j := &Journal{dir: dir, opt: opt.filled()}
	if err := json.Unmarshal(b, &j.meta); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrDamaged, metaFile, err)
	}
	if j.meta.Version != 1 {
		return nil, fmt.Errorf("this journal was written by a newer VirtoMir (format %d)", j.meta.Version)
	}
	return j.start()
}

func (j *Journal) save() error {
	b, err := json.MarshalIndent(&j.meta, "", " ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(j.dir, metaFile), b, 0o600)
}

func (j *Journal) basePath(d Disk) string { return filepath.Join(j.dir, "base-"+d.Target+".raw") }

func (j *Journal) start() (_ *Journal, err error) {
	j.views, j.room, j.wake = map[*View]struct{}{}, make(chan struct{}), make(chan struct{}, 1)
	j.failed, j.done, j.stop, j.ticked = make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		if err != nil {
			j.closeFiles()
		}
	}()
	for _, d := range j.meta.Disks {
		f, err := os.OpenFile(j.basePath(d), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, err
		}
		j.bases = append(j.bases, f)
		if st, err := f.Stat(); err != nil {
			return nil, err
		} else if j.meta.BaseReady && st.Size() != d.Size {
			return nil, fmt.Errorf("%w: the base image of %s has the wrong size", ErrDamaged, d.Target)
		} else if err := f.Truncate(d.Size); err != nil {
			return nil, err
		}
	}
	if err := j.load(); err != nil {
		return nil, err
	}
	j.dropStrayMemories()
	// A crash of the daemon alone leaves records that are not on the disk yet.
	if k := len(j.segs) - 1; k >= 0 {
		if f, err := os.Open(j.segs[k].path); err == nil {
			err = f.Sync()
			_ = f.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	j.durable, j.durableAt, j.until = j.seq, time.Unix(0, j.ts).UTC(), time.Unix(0, j.ts).UTC()
	// Nothing says how the last run ended: it did with its last record.
	if j.rebuildSpans() && !j.meta.Copy {
		if err := j.append(header{kind: recLost, off: j.ts}, []byte("VirtoMir or its host stopped"), j.opt.now()); err != nil {
			return nil, err
		}
	}
	go j.write()
	go j.tick()
	return j, nil
}

func segmentName(first uint64) string { return fmt.Sprintf("%016x.seg", first) }

func removeSegment(p string) error {
	_ = os.Remove(p + ".idx")
	return os.Remove(p)
}

// load reads the log's files.
func (j *Journal) load() error {
	names, err := filepath.Glob(filepath.Join(j.dir, "*.seg"))
	if err != nil {
		return err
	}
	slices.Sort(names)
	j.seq, j.ts = j.meta.Horizon, j.meta.HorizonTS
	broken := false
	for i, p := range names {
		first, err := strconv.ParseUint(strings.TrimSuffix(filepath.Base(p), ".seg"), 16, 64)
		if err != nil {
			continue
		}
		if broken || !j.meta.BaseReady { // without the records before it a segment is worth nothing
			if err := removeSegment(p); err != nil {
				return err
			}
			continue
		}
		s, err := readIndex(p, false)
		if err != nil || s.first != first {
			var torn bool
			if s, torn, err = scanSegment(p, j.meta.ID, first); err != nil {
				return err
			}
			broken = torn
			if s.size < segmentHeader { // a crash right after it was made
				if err := removeSegment(p); err != nil {
					return err
				}
				continue
			}
			if torn {
				if err := os.Truncate(p, s.size); err != nil {
					return err
				}
			}
		}
		if s.last <= j.meta.Horizon && !s.empty() { // rolled into the base, not deleted yet
			if err := removeSegment(p); err != nil {
				return err
			}
			continue
		}
		if first != j.seq+1 {
			return fmt.Errorf("%w: records %d to %d are missing", ErrDamaged, j.seq+1, first-1)
		}
		if !s.empty() {
			j.seq, j.ts = s.last, s.lastTS
		}
		j.segs = append(j.segs, s)
		if !s.sealed && !broken && i < len(names)-1 {
			if err := j.writeIndex(s); err != nil {
				return err
			}
		}
	}
	// The end of the log is written to again; one that was sealed gets a successor.
	if k := len(j.segs) - 1; k >= 0 && !j.segs[k].sealed {
		s := j.segs[k]
		f, err := os.OpenFile(s.path, os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Seek(s.size, io.SeekStart); err != nil {
			_ = f.Close()
			return err
		}
		j.cur, j.w = f, bufio.NewWriterSize(f, 1<<20)
	}
	if j.meta.RollTo > j.meta.Horizon {
		if len(j.segs) == 0 || j.segs[0].last != j.meta.RollTo {
			return fmt.Errorf("%w: the records its base was moving over are gone", ErrDamaged)
		}
		if err := j.rollOldest(true); err != nil {
			return err
		}
	}
	j.meta.Bookmarks = slices.DeleteFunc(j.meta.Bookmarks, func(b Bookmark) bool { return b.Seq > j.seq })
	return nil
}

// writeIndex seals a segment.
func (j *Journal) writeIndex(s *segment) error {
	b, err := s.encodeIndex()
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.index(), b, 0o600); err != nil {
		return err
	}
	j.mu.Lock()
	s.sealed, s.headers = true, nil
	j.mu.Unlock()
	return nil
}

// rebuildSpans reports whether a run was still going on at the end of the log.
func (j *Journal) rebuildSpans() (open bool) {
	j.spans = nil
	if j.meta.BaseReady && j.meta.Open {
		s := Span{From: time.Unix(0, j.meta.HorizonTS).UTC(), Open: true, fromSeq: j.meta.Horizon}
		if j.meta.Point != nil {
			s.Point, s.From, s.To = true, *j.meta.Point, *j.meta.Point
		}
		j.spans = append(j.spans, s)
	}
	for _, s := range j.segs {
		for _, m := range s.marks {
			j.applyMark(m)
		}
	}
	k := len(j.spans) - 1
	return k >= 0 && j.spans[k].Open && !j.spans[k].Point
}

// applyMark keeps the spans up to date. Under mu (or before anybody else has the journal).
func (j *Journal) applyMark(m mark) {
	at := time.Unix(0, m.TS).UTC()
	if k := len(j.spans) - 1; k >= 0 && j.spans[k].Open {
		s := &j.spans[k]
		s.Open, s.toSeq = false, m.Seq-1
		if !s.Point {
			s.To = at
			if m.Kind == recLost {
				s.To = m.At
			}
		}
	}
	switch m.Kind {
	case recReady:
		j.spans = append(j.spans, Span{From: at, Open: true, fromSeq: m.Seq})
	case recPoint:
		j.spans = append(j.spans, Span{From: m.At, To: m.At, Point: true, Open: true, fromSeq: m.Seq})
	}
}

// ---- The queue ------------------------------------------------------------------------------

func (j *Journal) push(it *item, forced bool, stall time.Duration) error {
	var timer <-chan time.Time
	j.mu.Lock()
	for {
		if j.err != nil || j.closing && !forced {
			err := j.err
			j.mu.Unlock()
			if err == nil {
				err = os.ErrClosed
			}
			return err
		}
		if forced || j.queued == 0 || j.queued+it.size() <= j.opt.QueueBytes {
			break
		}
		if timer == nil {
			t := time.NewTimer(stall)
			defer t.Stop()
			timer = t.C
		}
		room := j.room
		j.mu.Unlock()
		select {
		case <-room:
		case <-timer:
			return ErrOverload
		}
		j.mu.Lock()
	}
	j.queue = append(j.queue, it)
	j.queued += it.size()
	j.sent++
	if j.unsaved.IsZero() {
		j.unsaved = j.opt.now()
	}
	j.mu.Unlock()
	select {
	case j.wake <- struct{}{}:
	default:
	}
	return nil
}

// flush waits until everything queued so far is in the files.
func (j *Journal) flush() error { _, err := j.flushed(); return err }

// flushed answers the last record that is in the files now.
func (j *Journal) flushed() (uint64, error) {
	it := &item{kind: itBarrier}
	err := j.ask(it)
	return it.seq, err
}

func (j *Journal) ask(it *item) error {
	it.done = make(chan error, 1)
	if err := j.push(it, true, 0); err != nil {
		return err
	}
	select {
	case err := <-it.done:
		return err
	case <-j.failed:
		return j.Err()
	case <-j.done:
		return os.ErrClosed
	}
}

// Err is why the journal stopped working, or nil.
func (j *Journal) Err() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

func (j *Journal) fail(err error) {
	j.mu.Lock()
	first := j.err == nil
	if first {
		j.err = err
		close(j.failed)
		j.queue, j.queued = nil, 0
		close(j.room)
		j.room = make(chan struct{})
	}
	r := j.run
	j.mu.Unlock()
	if first && r != nil {
		r.end(err)
	}
}

// write is the one goroutine that writes: the queue's order is the log's.
func (j *Journal) write() {
	defer close(j.done)
	for {
		j.mu.Lock()
		batch, closing, err := j.queue, j.closing, j.err
		j.queue = nil
		j.mu.Unlock()
		if err != nil {
			return
		}
		if len(batch) == 0 {
			if closing {
				return
			}
			select {
			case <-j.wake:
			case <-j.failed:
			}
			continue
		}
		for i, it := range batch {
			err := j.apply(it)
			if err == nil && it.done != nil {
				err = j.flushFile()
			}
			if err != nil {
				j.fail(err)
				return
			}
			if it.done != nil {
				it.seq = j.seq
				it.done <- it.answer
			}
			batch[i] = nil
			j.mu.Lock()
			j.queued = max(0, j.queued-it.size())
			close(j.room)
			j.room = make(chan struct{})
			j.mu.Unlock()
		}
		if err := j.flushFile(); err != nil {
			j.fail(err)
			return
		}
	}
}

func (j *Journal) flushFile() error {
	if j.w == nil {
		return nil
	}
	return j.w.Flush()
}

func (j *Journal) apply(it *item) error {
	switch it.kind {
	case itWrite:
		if isZero(it.data) {
			return j.applyZero(it.disk, it.off, int64(len(it.data)), it.at)
		}
		return j.applyWrite(it.disk, it.off, it.data, it.at)
	case itZero:
		return j.applyZero(it.disk, it.off, it.n, it.at)
	case itBegin:
		return j.applyBegin(it)
	case itReady, itPoint:
		return j.applyWhole(it)
	case itLost:
		was := j.getPhase()
		j.dropCompare()
		j.setPhase(idle)
		if was != live && was != syncing {
			return nil
		}
		return j.append(header{kind: recLost, off: max(j.ts, it.at.UnixNano())}, []byte(it.text), it.at)
	case itSeal:
		if j.cur == nil {
			return nil
		}
		return j.rotate()
	case itXML:
		return j.define(it.text)
	case itBookmark:
		j.mu.Lock()
		defer j.mu.Unlock()
		k := len(j.spans) - 1
		if k < 0 || !j.spans[k].Open {
			it.answer = ErrNoMoment
			return nil
		}
		if it.mark.Seq = j.seq; j.spans[k].Point {
			it.mark.At = j.spans[k].From
		}
		j.meta.Bookmarks = append(j.meta.Bookmarks, *it.mark)
		return j.save()
	}
	return j.applyCopied(it)
}

func (j *Journal) getPhase() phase {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.phase
}

func (j *Journal) setPhase(p phase) {
	j.mu.Lock()
	j.phase = p
	j.mu.Unlock()
}

func (j *Journal) dropCompare() {
	if j.compare != nil {
		_ = j.compare.Close()
		j.compare, j.touched = nil, nil
	}
}

func (j *Journal) applyBegin(it *item) error {
	j.dropCompare()
	if !j.meta.BaseReady {
		// What an earlier attempt left in the base is of no use.
		for i, f := range j.bases {
			if err := errors.Join(f.Truncate(0), f.Truncate(j.meta.Disks[i].Size)); err != nil {
				return err
			}
		}
		j.setPhase(fresh)
		return nil
	}
	if err := j.append(header{kind: recSync}, nil, it.at); err != nil {
		return err
	}
	j.setPhase(syncing)
	if !it.full {
		return nil
	}
	if err := j.flushFile(); err != nil {
		return err
	}
	v, err := j.view(j.seq)
	if err != nil {
		return err
	}
	j.compare = v
	for range j.meta.Disks {
		j.touched = append(j.touched, index{})
	}
	return nil
}

// applyWhole: the disks are whole now.
func (j *Journal) applyWhole(it *item) error {
	p := j.getPhase()
	if p == fresh {
		for _, f := range j.bases {
			if err := f.Sync(); err != nil {
				return err
			}
		}
		j.mu.Lock()
		j.ts = max(j.ts, it.at.UnixNano())
		j.meta.BaseReady, j.meta.HorizonTS = true, j.ts
		err := j.save()
		j.mu.Unlock()
		if err != nil {
			return err
		}
	} else if p != syncing {
		return nil
	}
	j.dropCompare()
	h, payload, next := header{kind: recReady}, []byte(nil), live
	if it.kind == itPoint {
		h.kind, next = recPoint, idle
		payload = binary.LittleEndian.AppendUint64(nil, uint64(it.at.UnixNano()))
	}
	j.setPhase(next)
	return j.append(h, payload, it.at)
}

func (j *Journal) applyWrite(disk int, off int64, p []byte, at time.Time) error {
	switch j.getPhase() {
	case fresh:
		_, err := j.bases[disk].WriteAt(p, off)
		return err
	case idle:
		return nil
	case syncing:
		if j.compare != nil {
			return j.applyChanged(disk, off, p, at)
		}
	}
	return j.appendData(disk, off, p, at)
}

func (j *Journal) appendData(disk int, off int64, p []byte, at time.Time) error {
	for len(p) > 0 {
		k := min(len(p), maxPayload)
		if err := j.append(header{kind: recData, disk: uint8(disk), off: off, n: int64(k)}, p[:k], at); err != nil {
			return err
		}
		p, off = p[k:], off+int64(k)
	}
	return nil
}

func (j *Journal) applyZero(disk int, off, n int64, at time.Time) error {
	switch j.getPhase() {
	case fresh:
		return punch(j.bases[disk], off, n)
	case idle:
		return nil
	case syncing:
		if j.compare != nil {
			zeros := make([]byte, min(n, 1<<20))
			for n > 0 {
				k := min(n, int64(len(zeros)))
				if err := j.applyChanged(disk, off, zeros[:k], at); err != nil {
					return err
				}
				off, n = off+k, n-k
			}
			return nil
		}
	}
	return j.append(header{kind: recZero, disk: uint8(disk), off: off, n: n}, nil, at)
}

// applyChanged keeps only the parts of a write that differ from what the journal has.
func (j *Journal) applyChanged(disk int, off int64, p []byte, at time.Time) error {
	const block = 4096
	was := make([]byte, len(p))
	if _, err := j.compare.ReadDisk(disk, was, off); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	// The view does not know what was written since the comparison began.
	newer := make([]bool, (len(p)+block-1)/block)
	_ = j.touched[disk].each(off, int64(len(p)), func(o, n int64, q *piece) error {
		if q != nil {
			for b := (o - off) / block; b*block < o-off+n; b++ {
				newer[b] = true
			}
		}
		return nil
	})
	differs := func(b int) bool {
		lo, hi := b*block, min(len(p), (b+1)*block)
		return newer[b] || !bytes.Equal(p[lo:hi], was[lo:hi])
	}
	for b := 0; b < len(newer); {
		if !differs(b) {
			b++
			continue
		}
		from := b
		for b < len(newer) && differs(b) {
			b++
		}
		lo, hi := from*block, min(len(p), b*block)
		o := off + int64(lo)
		j.touched[disk].put(o, int64(hi-lo), 0, -1)
		var err error
		if isZero(p[lo:hi]) {
			err = j.append(header{kind: recZero, disk: uint8(disk), off: o, n: int64(hi - lo)}, nil, at)
		} else {
			err = j.appendData(disk, o, p[lo:hi], at)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func isZero(p []byte) bool {
	// Comparing the slice with itself, one byte on, uses the fast comparison.
	return len(p) == 0 || p[0] == 0 && bytes.Equal(p[1:], p[:len(p)-1])
}

// append writes one record. Its number and time are given here.
func (j *Journal) append(h header, payload []byte, at time.Time) error {
	if j.cur == nil || j.full() {
		if err := j.rotate(); err != nil {
			return err
		}
	}
	h.seq, h.ts = j.seq+1, max(j.ts+1, at.UnixNano())
	h.payload, h.crc = uint32(len(payload)), checksum(payload)
	return j.put(h, payload)
}

// put writes a record that has its number.
func (j *Journal) put(h header, payload []byte) error {
	raw := make([]byte, headerSize)
	h.encode(raw)
	if _, err := j.w.Write(raw); err != nil {
		return err
	}
	if _, err := j.w.Write(payload); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	s := j.segs[len(j.segs)-1]
	s.note(h, payload, raw)
	if h.kind.mark() {
		j.applyMark(s.marks[len(s.marks)-1])
	}
	j.seq, j.ts = h.seq, h.ts
	return nil
}

// full: the segment that is written to is large or old enough.
func (j *Journal) full() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := j.segs[len(j.segs)-1]
	return !s.empty() && (s.size >= j.opt.SegmentBytes || j.opt.now().Sub(s.began()) >= j.opt.SegmentAge)
}

// rotate makes the current segment permanent, then starts the next one: only the last segment
// can ever have a torn end.
func (j *Journal) rotate() error {
	if j.cur != nil {
		if err := j.w.Flush(); err != nil {
			return err
		}
		if err := j.cur.Sync(); err != nil {
			return err
		}
		if err := j.writeIndex(j.segs[len(j.segs)-1]); err != nil {
			return err
		}
	}
	first := j.seq + 1
	p := filepath.Join(j.dir, segmentName(first))
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(segmentHead(j.meta.ID, first)); err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = syncDir(j.dir)
	}
	if err != nil {
		_ = f.Close()
		return err
	}
	j.curMu.Lock()
	if j.cur != nil {
		_ = j.cur.Close()
	}
	j.cur, j.w = f, bufio.NewWriterSize(f, 1<<20)
	j.curMu.Unlock()
	j.mu.Lock()
	j.segs = append(j.segs, &segment{path: p, first: first, last: first - 1, size: segmentHeader})
	j.mu.Unlock()
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ---- Once a second --------------------------------------------------------------------------

func (j *Journal) tick() {
	defer close(j.ticked)
	t := time.NewTicker(j.opt.SyncEvery)
	defer t.Stop()
	for {
		select {
		case <-j.stop:
			return
		case <-j.failed:
			return
		case <-t.C:
		}
		err := j.Sync()
		if free, ok := freeBytes(j.dir); err == nil && ok && free < j.minFree() && (j.getPhase() != idle || j.meta.Copy) {
			err = ErrNoSpace
		}
		if err == nil {
			err = j.Roll()
		}
		if err != nil {
			j.fail(err)
			return
		}
	}
}

func (j *Journal) minFree() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.opt.MinFree
}

// Sync makes what was written so far survive a power cut.
func (j *Journal) Sync() error {
	j.mu.Lock()
	if j.unsaved.IsZero() || j.phase == fresh {
		j.mu.Unlock()
		return nil
	}
	sent, at := j.sent, j.opt.now()
	j.mu.Unlock()
	seq, err := j.flushed()
	if err != nil {
		return err
	}
	j.curMu.RLock()
	if j.cur != nil {
		err = j.cur.Sync()
	}
	j.curMu.RUnlock()
	if err != nil {
		return err
	}
	j.mu.Lock()
	j.durable, j.durableAt = max(j.durable, seq), at
	if j.unsaved = at; j.sent <= sent+1 { // the barrier of this flush counts too
		j.unsaved = time.Time{}
	}
	j.mu.Unlock()
	return nil
}

// Roll moves the oldest segments into the base while they are too old or the log too large.
func (j *Journal) Roll() error {
	for {
		j.mu.Lock()
		var total int64
		for _, s := range j.segs {
			total += s.size
		}
		ok := len(j.segs) > 1 && j.segs[0].sealed && (total > j.opt.MaxBytes || j.opt.now().Sub(time.Unix(0, j.segs[0].lastTS)) > j.opt.Keep)
		for v := range j.views {
			ok = ok && v.Seq >= j.segs[0].last
		}
		j.mu.Unlock()
		if !ok {
			return nil
		}
		if err := j.rollOldest(false); err != nil {
			return err
		}
	}
}

// rollOldest writes the oldest segment into the base. The new horizon is promised first: from
// then on nobody is shown an earlier moment, so a base that is half moved is never read as one.
func (j *Journal) rollOldest(again bool) error {
	j.rolling.Lock()
	defer j.rolling.Unlock()
	j.mu.Lock()
	s := j.segs[0]
	open, point := j.meta.Open, j.meta.Point
	for _, m := range s.marks {
		open, point = m.Kind == recReady || m.Kind == recPoint, nil
		if m.Kind == recPoint {
			at := m.At
			point = &at
		}
	}
	if !again {
		for v := range j.views {
			if v.Seq < s.last { // opened just now
				j.mu.Unlock()
				return nil
			}
		}
		j.meta.RollTo = s.last
		j.trimSpans(s.last, s.lastTS)
		if err := j.save(); err != nil {
			j.mu.Unlock()
			return err
		}
	}
	j.mu.Unlock()

	if err := j.applySegment(s); err != nil {
		return err
	}
	for _, f := range j.bases {
		if err := f.Sync(); err != nil {
			return err
		}
	}
	j.mu.Lock()
	j.meta.Horizon, j.meta.HorizonTS, j.meta.Open, j.meta.Point = s.last, s.lastTS, open, point
	err := j.save()
	if err == nil {
		j.segs = j.segs[1:]
	}
	j.mu.Unlock()
	if err != nil {
		return err
	}
	return removeSegment(s.path)
}

// trimSpans forgets the moments before the new horizon. Under mu.
func (j *Journal) trimSpans(h uint64, ts int64) {
	j.spans = slices.DeleteFunc(j.spans, func(s Span) bool { return !s.Open && s.toSeq < h })
	if len(j.spans) > 0 && j.spans[0].fromSeq < h {
		s := &j.spans[0]
		s.fromSeq = h
		if !s.Point {
			s.From = time.Unix(0, ts).UTC()
			if !s.Open && s.To.Before(s.From) {
				s.To = s.From
			}
		}
	}
	j.meta.Bookmarks = slices.DeleteFunc(j.meta.Bookmarks, func(b Bookmark) bool { return b.Seq < h })
	// The definition that was valid at the horizon stays.
	for len(j.meta.Definitions) > 1 && j.meta.Definitions[1].Seq <= h {
		_ = os.Remove(filepath.Join(j.dir, filepath.Base(j.meta.Definitions[0].File)))
		j.meta.Definitions = j.meta.Definitions[1:]
	}
}

func (j *Journal) applySegment(s *segment) error {
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	if _, err := io.CopyN(io.Discard, r, segmentHeader); err != nil {
		return err
	}
	raw, buf := make([]byte, headerSize), make([]byte, maxPayload)
	for seq := s.first; seq <= s.last; seq++ {
		var h header
		if _, err := io.ReadFull(r, raw); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrDamaged, s.path, err)
		}
		if err := h.decode(raw); err != nil || h.seq != seq {
			return fmt.Errorf("%w: record %d in %s", ErrDamaged, seq, s.path)
		}
		p := buf[:h.payload]
		if _, err := io.ReadFull(r, p); err != nil || checksum(p) != h.crc {
			return fmt.Errorf("%w: record %d in %s", ErrDamaged, seq, s.path)
		}
		if h.kind.mark() {
			continue
		}
		if int(h.disk) >= len(j.bases) || h.off+h.n > j.meta.Disks[h.disk].Size {
			return fmt.Errorf("%w: record %d is outside the disks", ErrDamaged, seq)
		}
		if h.kind == recZero {
			err = punch(j.bases[h.disk], h.off, h.n)
		} else {
			_, err = j.bases[h.disk].WriteAt(p, h.off)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// ---- Moments --------------------------------------------------------------------------------

// Moment is a state one can go back to.
type Moment struct {
	Seq uint64    `json:"seq"`
	At  time.Time `json:"at"`
}

// At finds the newest whole state at or before t.
func (j *Journal) At(t time.Time) (Moment, error) {
	if err := j.flushIfRunning(); err != nil {
		return Moment{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, s := range slices.Backward(j.spans) {
		switch {
		case s.From.After(t):
		case s.Point:
			return Moment{s.fromSeq, s.From}, nil
		case !s.Open && !t.Before(s.To):
			return Moment{s.toSeq, s.To}, nil
		default:
			if j.meta.Copy && t.After(j.until) {
				t = j.until
			}
			seq, err := j.seqAt(t.UnixNano())
			if err != nil {
				return Moment{}, err
			}
			return Moment{max(seq, s.fromSeq), t.UTC()}, nil
		}
	}
	return Moment{}, ErrNoMoment
}

// flushIfRunning: a journal that has failed can still be read as far as it was written.
func (j *Journal) flushIfRunning() error {
	if err := j.flush(); err != nil && j.Err() == nil {
		return err
	}
	return nil
}

// seqAt is the last record not newer than ts. Under mu.
func (j *Journal) seqAt(ts int64) (uint64, error) {
	seq := max(j.meta.Horizon, j.meta.RollTo)
	for _, s := range slices.Backward(j.segs) {
		if s.empty() || s.firstTS > ts {
			continue
		}
		if s.lastTS <= ts {
			return max(seq, s.last), nil
		}
		headers, err := j.headersOf(s)
		if err != nil {
			return 0, err
		}
		err = eachHeader(headers, func(h header, _ int64) error {
			if h.ts <= ts {
				seq = max(seq, h.seq)
			}
			return nil
		})
		return seq, err
	}
	return seq, nil
}

// View opens a state for reading; seq is of a Moment or a Bookmark.
func (j *Journal) View(seq uint64) (*View, error) {
	if err := j.flushIfRunning(); err != nil {
		return nil, err
	}
	j.mu.Lock()
	whole := slices.ContainsFunc(j.spans, func(s Span) bool { return seq >= s.fromSeq && (s.Open || seq <= s.toSeq) })
	j.mu.Unlock()
	if !whole {
		return nil, ErrNoMoment
	}
	return j.view(seq)
}

// Bookmark names the present moment.
func (j *Journal) Bookmark(name string) (Bookmark, error) {
	b := Bookmark{ID: newID(6), Name: name, At: j.opt.now().UTC()}
	if err := j.ask(&item{kind: itBookmark, mark: &b}); err != nil {
		return Bookmark{}, err
	}
	return b, nil
}

// BookmarkAt names an earlier moment.
func (j *Journal) BookmarkAt(name string, t time.Time) (Bookmark, error) {
	m, err := j.At(t)
	if err != nil {
		return Bookmark{}, err
	}
	b := Bookmark{ID: newID(6), Name: name, Seq: m.Seq, At: m.At}
	j.mu.Lock()
	defer j.mu.Unlock()
	if b.Seq < max(j.meta.Horizon, j.meta.RollTo) {
		return Bookmark{}, ErrNoMoment
	}
	j.meta.Bookmarks = append(j.meta.Bookmarks, b)
	return b, j.save()
}

// DropBookmark forgets a name; the moment stays as long as it is kept anyway.
func (j *Journal) DropBookmark(id string) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := len(j.meta.Bookmarks)
	j.meta.Bookmarks = slices.DeleteFunc(j.meta.Bookmarks, func(b Bookmark) bool { return b.ID == id })
	if len(j.meta.Bookmarks) == n {
		return false, nil
	}
	return true, j.save()
}

// define keeps the machine's definition when it changed.
func (j *Journal) define(xml string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if k := len(j.meta.Definitions) - 1; k >= 0 {
		if b, err := os.ReadFile(filepath.Join(j.dir, filepath.Base(j.meta.Definitions[k].File))); err == nil && string(b) == xml {
			return nil
		}
	}
	d := definition{Seq: j.seq, File: "machine-" + newID(6) + ".xml"}
	if err := atomicfile.Write(filepath.Join(j.dir, d.File), []byte(xml), 0o600); err != nil {
		return err
	}
	j.meta.Definitions = append(j.meta.Definitions, d)
	return j.save()
}

// Definition is the machine's XML as it was at seq.
func (j *Journal) Definition(seq uint64) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.meta.Definitions) == 0 {
		return "", errors.New("the journal has no definition of the machine")
	}
	d := j.meta.Definitions[0]
	for _, x := range j.meta.Definitions {
		if x.Seq <= seq {
			d = x
		}
	}
	b, err := os.ReadFile(filepath.Join(j.dir, filepath.Base(d.File)))
	return string(b), err
}

// Activity is how much was written in a stretch of time.
type Activity struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Bytes int64     `json:"bytes"`
}

// Status is what the UI shows of a journal.
type Status struct {
	Disks     []Disk     `json:"disks"`
	Spans     []Span     `json:"spans"`
	Bookmarks []Bookmark `json:"bookmarks"`
	Activity  []Activity `json:"activity"`
	LogBytes  int64      `json:"logBytes"`
	BaseBytes int64      `json:"baseBytes"`
	// Phase: idle, first (the first copy), compare (after a break), live.
	Phase       string `json:"phase"`
	QueuedBytes int64  `json:"queuedBytes"`
	// LagMs is the age of the oldest write a power cut on the journal's host would lose.
	LagMs int64  `json:"lagMs"`
	Error string `json:"error,omitempty"`
	// Memory is the moment a machine can run on from; zero: it would start anew.
	Memory      time.Time `json:"memory,omitzero"`
	MemoryBytes int64     `json:"memoryBytes,omitempty"`
}

var phaseNames = map[phase]string{idle: "idle", fresh: "first", syncing: "compare", live: "live"}

// Status describes the journal now.
func (j *Journal) Status() Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.opt.now().UTC()
	s := Status{Disks: slices.Clone(j.meta.Disks), Spans: append([]Span{}, j.spans...), Bookmarks: append([]Bookmark{}, j.meta.Bookmarks...),
		Activity: []Activity{}, Phase: phaseNames[j.phase], QueuedBytes: j.queued}
	for i := range s.Spans {
		if s.Spans[i].Point {
			s.Spans[i].Open = false
		} else if s.Spans[i].Open {
			if s.Spans[i].To = now; j.meta.Copy {
				s.Spans[i].To = j.until
			}
		}
	}
	for _, seg := range j.segs {
		s.LogBytes += seg.size
		if !seg.empty() {
			s.Activity = append(s.Activity, Activity{time.Unix(0, seg.firstTS).UTC(), time.Unix(0, seg.lastTS).UTC(), seg.size})
		}
	}
	for _, d := range j.meta.Disks {
		s.BaseBytes += usedBytes(j.basePath(d))
	}
	if !j.unsaved.IsZero() && j.phase != fresh {
		s.LagMs = max(0, now.Sub(j.unsaved).Milliseconds())
	}
	if k := len(j.meta.Memories) - 1; k >= 0 && j.meta.Memories[k].Seq >= max(j.meta.Horizon, j.meta.RollTo) {
		s.Memory, s.MemoryBytes = j.meta.Memories[k].At, j.meta.Memories[k].Bytes
	}
	if j.err != nil {
		s.Error = j.err.Error()
	}
	return s
}

// SetLimits changes how much is kept.
func (j *Journal) SetLimits(keep time.Duration, maxBytes, minFree int64) {
	o := Options{Keep: keep, MaxBytes: maxBytes}.filled()
	j.mu.Lock()
	defer j.mu.Unlock()
	j.opt.Keep, j.opt.MaxBytes, j.opt.MinFree = o.Keep, o.MaxBytes, minFree
}

// Close ends the run under way and closes the files; views have to be closed first.
func (j *Journal) Close() error {
	j.mu.Lock()
	r := j.run
	j.mu.Unlock()
	if r != nil {
		r.Lost("the journal was closed")
	}
	j.mu.Lock()
	if j.closing {
		j.mu.Unlock()
		return nil
	}
	j.closing = true
	j.mu.Unlock()
	close(j.stop)
	<-j.ticked
	select {
	case j.wake <- struct{}{}:
	default:
	}
	<-j.done
	err := j.Err()
	if err == nil && j.cur != nil {
		err = j.cur.Sync()
	}
	j.dropCompare()
	j.closeFiles()
	return err
}

func (j *Journal) closeFiles() {
	for _, f := range append(slices.Clone(j.bases), j.cur) {
		if f != nil {
			_ = f.Close()
		}
	}
}

func writeZeros(f *os.File, off, n int64) error {
	z := make([]byte, min(n, 1<<20))
	for n > 0 {
		k := min(n, int64(len(z)))
		if _, err := f.WriteAt(z[:k], off); err != nil {
			return err
		}
		off, n = off+k, n-k
	}
	return nil
}
