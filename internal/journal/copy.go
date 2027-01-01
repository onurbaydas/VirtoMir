package journal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// A journal can be kept a second time, on a host that does not see its storage. The copy is the
// same journal: the base as it was at the horizon, then every record with its own number and
// time. So it always knows where to go on, a break costs nothing but the time it lasts, and it
// is read, rolled and taken over like any other.
//
// Only records that survive a power cut here are sent. Otherwise this host could start again
// without some of them and give their numbers to others.

// horizon is what a base stands for.
type horizon struct {
	Seq   uint64     `json:"seq"`
	TS    int64      `json:"ts"`
	Open  bool       `json:"open"`
	Point *time.Time `json:"point,omitempty"`
}

// CopyState is how far a copy is.
type CopyState struct {
	// Journal is the ID of the newest one that is complete; "": there is none.
	Journal string `json:"journal"`
	Seq     uint64 `json:"seq"`
	TS      int64  `json:"ts"`
	// Memory is the record the newest saved memory belongs to.
	Memory uint64 `json:"memory,omitempty"`
	// Until: the copy has every moment up to here.
	Until time.Time `json:"until,omitzero"`
}

type hello struct {
	From       owner  `json:"from"`
	Journal    string `json:"journal"`
	Name       string `json:"name"` // of the generation's folder
	Disks      []Disk `json:"disks"`
	Everything bool   `json:"everything"` // the base comes first
}

var errBehind = errors.New("the copy is further back than the journal goes")

// ---- Reading what is sent -------------------------------------------------------------------

// tail reads records in order while the journal goes on.
type tail struct {
	j     *Journal
	next  uint64
	f     *os.File
	first uint64 // of the segment in f
	pos   int64
}

func (t *tail) close() {
	if t.f != nil {
		_ = t.f.Close()
		t.f = nil
	}
}

// open finds the segment with the next record.
func (t *tail) open() error {
	was := t.first
	t.close()
	t.j.mu.Lock()
	defer t.j.mu.Unlock()
	if t.next <= max(t.j.meta.Horizon, t.j.meta.RollTo) {
		return errBehind
	}
	for _, s := range t.j.segs {
		if s.empty() || s.last < t.next {
			continue
		}
		if s.first > t.next || s.first == was {
			return fmt.Errorf("%w: record %d is missing", ErrDamaged, t.next)
		}
		f, err := os.Open(s.path)
		if err != nil {
			return err
		}
		t.f, t.first, t.pos = f, s.first, segmentHeader
		return nil
	}
	return fmt.Errorf("%w: record %d is missing", ErrDamaged, t.next)
}

// read hands the records up to last to f.
func (t *tail) read(last uint64, f func(raw, payload []byte) error) error {
	raw, buf := make([]byte, headerSize), make([]byte, maxPayload)
	var r *bufio.Reader
	for t.next <= last {
		if t.f == nil {
			if err := t.open(); err != nil {
				return err
			}
			r = nil
		}
		if r == nil {
			r = bufio.NewReaderSize(io.NewSectionReader(t.f, t.pos, math.MaxInt64-t.pos), 1<<20)
		}
		_, err := io.ReadFull(r, raw)
		if errors.Is(err, io.EOF) { // the next record is in the next segment
			t.close()
			continue
		}
		var h header
		if err == nil {
			err = h.decode(raw)
		}
		if err != nil {
			return fmt.Errorf("%w: record %d: %v", ErrDamaged, t.next, err)
		}
		if h.seq < t.next {
			if _, err := r.Discard(int(h.payload)); err != nil {
				return fmt.Errorf("%w: record %d: %v", ErrDamaged, h.seq, err)
			}
			t.pos += headerSize + int64(h.payload)
			continue
		}
		p := buf[:h.payload]
		if _, err := io.ReadFull(r, p); err != nil || h.seq != t.next || checksum(p) != h.crc {
			return fmt.Errorf("%w: record %d", ErrDamaged, t.next)
		}
		if err := f(raw, p); err != nil {
			return err
		}
		t.pos += headerSize + int64(h.payload)
		t.next++
	}
	return nil
}

// has says whether record seq is there and is the same one.
func (j *Journal) has(seq uint64, ts int64) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seq == j.meta.Horizon {
		return ts == j.meta.HorizonTS
	}
	if seq < max(j.meta.Horizon, j.meta.RollTo) || seq > j.durable {
		return false
	}
	for _, s := range j.segs {
		if s.empty() || s.last < seq {
			continue
		}
		headers, err := j.headersOf(s)
		same := false
		if err == nil {
			_ = eachHeader(headers, func(h header, _ int64) error {
				same = same || h.seq == seq && h.ts == ts
				return nil
			})
		}
		return same
	}
	return false
}

// start of a whole copy: a view of the horizon, and what it is.
func (j *Journal) fromHorizon() (*View, horizon, error) {
	j.rolling.Lock() // so the base is not between two horizons
	defer j.rolling.Unlock()
	j.mu.Lock()
	h := horizon{j.meta.Horizon, j.meta.HorizonTS, j.meta.Open, j.meta.Point}
	j.mu.Unlock()
	v, err := j.view(h.Seq)
	return v, h, err
}

// wire writes the records of a stream.
type sender struct{ w *bufio.Writer }

func (s sender) raw(raw, payload []byte) error {
	if _, err := s.w.Write(raw); err != nil {
		return err
	}
	_, err := s.w.Write(payload)
	return err
}

func (s sender) send(h header, payload []byte) error {
	h.payload, h.crc = uint32(len(payload)), checksum(payload)
	raw := make([]byte, headerSize)
	h.encode(raw)
	return s.raw(raw, payload)
}

func (s sender) json(k kind, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxPayload {
		return errors.New("too long for a record")
	}
	return s.send(header{kind: k}, b)
}

// shipment is one connection's worth of a journal.
type shipment struct {
	j    *Journal
	name string
	from owner
	to   CopyState
	// live ends a shipment that is up to date, so the other side confirms it.
	live time.Duration
	rate int64 // bytes a second of the base
	// progress of the base, 0 to 1.
	progress func(float64)
}

// write sends what is missing there, then what is added, for a while.
func (s shipment) write(ctx context.Context, out io.Writer) error {
	j := s.j
	w := sender{bufio.NewWriterSize(out, 1<<20)}
	same := s.to.Journal == j.meta.ID && j.has(s.to.Seq, s.to.TS)
	if err := w.json(recHello, hello{From: s.from, Journal: j.meta.ID, Name: s.name, Disks: j.meta.Disks, Everything: !same}); err != nil {
		return err
	}
	at := s.to.Seq
	if !same {
		h, err := s.base(ctx, w)
		if err != nil {
			return err
		}
		at, s.to.Memory = h.Seq, 0
	}
	t := &tail{j: j, next: at + 1}
	defer t.close()
	defined, named := 0, ""
	began := time.Now()
	for {
		if err := j.Err(); err != nil && !errors.Is(err, ErrNoSpace) {
			return err
		}
		j.mu.Lock()
		last, until, defs := j.durable, j.durableAt, slices.Clone(j.meta.Definitions)
		k := len(j.spans) - 1
		whole := j.phase == live && j.unsaved.IsZero() && k >= 0 && j.spans[k].Open
		if whole { // nothing was written since: it is up to date now
			until = j.opt.now()
		}
		names, _ := json.Marshal(j.meta.Bookmarks)
		j.mu.Unlock()
		// A definition belongs behind the record it was made at.
		define := func(upTo uint64) error {
			for ; defined < len(defs) && defs[defined].Seq <= upTo; defined++ {
				b, err := os.ReadFile(filepath.Join(j.dir, filepath.Base(defs[defined].File)))
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				if later := defined+1 < len(defs) && defs[defined+1].Seq <= at; later {
					continue // it was sent before this connection
				}
				if err := w.send(header{kind: recXML}, b); err != nil {
					return err
				}
			}
			return nil
		}
		if err := define(t.next - 1); err != nil {
			return err
		}
		if err := t.read(last, func(raw, p []byte) error {
			if err := w.raw(raw, p); err != nil {
				return err
			}
			return errors.Join(ctx.Err(), define(t.next))
		}); err != nil {
			return err
		}
		if string(names) != named {
			named = string(names)
			if err := w.send(header{kind: recNames}, names); err != nil {
				return err
			}
		}
		if err := s.memory(ctx, w, t.next-1); err != nil {
			return err
		}
		if !until.IsZero() {
			if err := w.send(header{kind: recAlive, ts: until.UnixNano()}, nil); err != nil {
				return err
			}
		}
		if err := w.w.Flush(); err != nil {
			return err
		}
		if time.Since(began) >= s.live {
			return nil
		}
		if !sleep(ctx, j.opt.SyncEvery) {
			return ctx.Err()
		}
	}
}

// base sends the disks as they are at the horizon. Meanwhile the log cannot be rolled, so it
// gives up before that becomes a problem for the machine's own protection.
func (s shipment) base(ctx context.Context, w sender) (horizon, error) {
	j := s.j
	v, h, err := j.fromHorizon()
	if err != nil {
		return h, err
	}
	defer v.Close()
	var total, done int64
	for _, d := range v.disks {
		total += max(usedBytes(j.basePath(d)), 1)
	}
	began, looked := time.Now(), time.Time{}
	for i := range v.disks {
		if err := v.Walk(ctx, i, func(off int64, p []byte) error {
			if time.Since(looked) > time.Second {
				looked = time.Now()
				if s.progress != nil {
					s.progress(min(1, float64(done)/float64(total)))
				}
				if err := j.roomToWait(); err != nil {
					return err
				}
			}
			done += int64(len(p))
			if s.rate > 0 {
				if ahead := time.Duration(float64(done)/float64(s.rate)*float64(time.Second)) - time.Since(began); ahead > 10*time.Millisecond && !sleep(ctx, ahead) {
					return ctx.Err()
				}
			}
			return w.send(header{kind: recBase, disk: uint8(i), off: off, n: int64(len(p))}, p)
		}); err != nil {
			return h, err
		}
	}
	return h, w.json(recWhole, h)
}

func (j *Journal) roomToWait() error {
	var log int64
	j.mu.Lock()
	for _, s := range j.segs {
		log += s.size
	}
	most, free := j.opt.MaxBytes, j.opt.MinFree
	j.mu.Unlock()
	if log > most+most/2 {
		return errors.New("the first copy takes so long that the journal outgrows its limit; raise the limit")
	}
	if have, ok := freeBytes(j.dir); ok && have < 2*free {
		return errors.New("the journal's storage is too full to wait for the first copy")
	}
	return nil
}

// ---- Writing what comes ---------------------------------------------------------------------

func (j *Journal) applyCopied(it *item) error {
	switch it.kind {
	case itBase:
		if _, err := j.bases[it.disk].WriteAt(it.data, it.off); err != nil {
			return err
		}
	case itWhole:
		for _, f := range j.bases {
			if err := f.Sync(); err != nil {
				return err
			}
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		h := it.from
		j.seq, j.ts, j.durable, j.until = h.Seq, h.TS, h.Seq, time.Unix(0, h.TS).UTC()
		j.meta.BaseReady, j.meta.Horizon, j.meta.HorizonTS, j.meta.Open, j.meta.Point = true, h.Seq, h.TS, h.Open, h.Point
		j.rebuildSpans()
		return j.save()
	case itRecord:
		if it.head.seq != j.seq+1 || it.head.ts < j.ts {
			return fmt.Errorf("%w: record %d came after %d", ErrDamaged, it.head.seq, j.seq)
		}
		if j.cur == nil || j.full() {
			if err := j.rotate(); err != nil {
				return err
			}
		}
		if err := j.put(it.head, it.data); err != nil {
			return err
		}
		j.mu.Lock()
		if t := time.Unix(0, j.ts).UTC(); t.After(j.until) {
			j.until = t
		}
		j.mu.Unlock()
	}
	return nil
}

// patience is how long a copy's storage may take for what is in memory: unlike a machine, the
// other host can wait.
const patience = 2 * time.Minute

// take reads a stream into a copy. open gives it the journal the stream is about.
func take(ctx context.Context, in io.Reader, open func(hello) (*Journal, error), beat func()) (err error) {
	r := bufio.NewReaderSize(in, 1<<20)
	raw := make([]byte, headerSize)
	var j *Journal
	var mem memoryIn
	defer mem.close()
	beaten := time.Now()
	for ctx.Err() == nil {
		if j != nil && time.Since(beaten) > time.Second {
			beaten = time.Now()
			beat()
		}
		if _, err := io.ReadFull(r, raw); errors.Is(err, io.EOF) {
			if j == nil {
				return invalidf("The other host sent nothing.")
			}
			return nil
		} else if err != nil {
			return err
		}
		var h header
		if err := h.decodeUpTo(raw, recRemember); err != nil {
			return fmt.Errorf("the stream is damaged: %w", err)
		}
		p := make([]byte, h.payload)
		if _, err := io.ReadFull(r, p); err != nil {
			return err
		}
		if checksum(p) != h.crc {
			return errors.New("the stream is damaged")
		}
		if (j == nil) != (h.kind == recHello) {
			return invalidf("The stream does not begin as it should.")
		}
		push := func(it *item) error { return j.push(it, false, patience) }
		switch h.kind {
		case recHello:
			var x hello
			if err = json.Unmarshal(p, &x); err == nil {
				j, err = open(x)
			}
		case recBase:
			if j.Started() || int(h.disk) >= len(j.meta.Disks) || h.off+int64(len(p)) > j.meta.Disks[h.disk].Size {
				return invalidf("The stream has a part outside the disks.")
			}
			err = push(&item{kind: itBase, disk: int(h.disk), off: h.off, data: p})
		case recWhole:
			it := &item{kind: itWhole}
			if j.Started() {
				return invalidf("The stream has two beginnings.")
			}
			if err = json.Unmarshal(p, &it.from); err == nil {
				err = j.ask(it)
			}
		case recXML:
			err = push(&item{kind: itXML, text: string(p)})
		case recMemory:
			if !j.Started() {
				return invalidf("The stream has records without a beginning.")
			}
			err = mem.write(j, h.off, p)
		case recRemember:
			err = mem.done(j, p)
		case recNames:
			var b []Bookmark
			if err = errors.Join(json.Unmarshal(p, &b), j.flush()); err == nil {
				err = j.setBookmarks(b)
			}
		case recAlive:
			if err = j.flush(); err == nil {
				j.mu.Lock()
				if t := time.Unix(0, h.ts).UTC(); t.After(j.until) {
					j.until = t
				}
				j.mu.Unlock()
				beat()
			}
		default:
			if !j.Started() {
				return invalidf("The stream has records without a beginning.")
			}
			if !h.kind.mark() && (int(h.disk) >= len(j.meta.Disks) || h.off+h.n > j.meta.Disks[h.disk].Size) {
				return invalidf("The stream has a record outside the disks.")
			}
			err = push(&item{kind: itRecord, head: h, data: p})
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (j *Journal) setBookmarks(b []Bookmark) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	b = slices.DeleteFunc(b, func(x Bookmark) bool { return x.Seq > j.seq || x.Seq < max(j.meta.Horizon, j.meta.RollTo) })
	if slices.Equal(b, j.meta.Bookmarks) {
		return nil
	}
	j.meta.Bookmarks = b
	return j.save()
}

// ---- The side that has the machine ----------------------------------------------------------

// Members carries copies to the other hosts of the cluster.
type Members interface {
	CopyState(ctx context.Context, host, uuid, pool string) (CopyState, error)
	// SendCopy hands everything write produces to the other host's TakeCopy.
	SendCopy(ctx context.Context, host, uuid, pool string, write func(io.Writer) error) (CopyState, error)
	DropCopy(ctx context.Context, host, uuid, pool string) error
}

// CopyInfo is a protection's copy as the UI shows it.
type CopyInfo struct {
	// State: waiting (for the first copy here), first, live or broken.
	State string    `json:"state"`
	Done  float64   `json:"done"`
	Until time.Time `json:"until,omitzero"`
	Error string    `json:"error,omitempty"`
}

const copyLive = 10 * time.Second

// ship keeps a protection's copy on another host up to date until ctx ends.
func (m *Manager) ship(ctx context.Context, p *protection, host, pool string) {
	set := func(f func(c *CopyInfo)) {
		m.mu.Lock()
		f(&p.copy)
		m.mu.Unlock()
	}
	set(func(c *CopyInfo) { *c = CopyInfo{State: "waiting"} })
	wait, broken := m.tickEvery, time.Time{}
	for ctx.Err() == nil {
		m.mu.Lock()
		var g *generation
		for _, x := range slices.Backward(p.gens) {
			if x.j.Started() {
				g = x
				break
			}
		}
		from := m.owner(p)
		m.mu.Unlock()
		if g == nil {
			if !sleep(ctx, 3*m.tickEvery) {
				return
			}
			continue
		}
		st, err := m.Members.CopyState(ctx, host, p.UUID, pool)
		if err == nil {
			x := shipment{j: g.j, name: filepath.Base(g.dir), from: from, to: st, live: copyLive, rate: firstRate,
				progress: func(f float64) { set(func(c *CopyInfo) { c.State, c.Done, c.Error = "first", f, "" }) }}
			if m.tickEvery < time.Second { // tests
				x.live = m.tickEvery
			}
			st, err = m.Members.SendCopy(ctx, host, p.UUID, pool, func(w io.Writer) error { return x.write(ctx, w) })
		}
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			wait, broken = m.tickEvery, time.Time{}
			m.alertCopy(from, nil)
			set(func(c *CopyInfo) { *c = CopyInfo{State: "live", Done: 1, Until: st.Until} })
		default:
			set(func(c *CopyInfo) { c.State, c.Error = "broken", err.Error() })
			if broken.IsZero() {
				broken = time.Now()
			}
			if time.Since(broken) > 10*m.backoff { // a restart over there is no news
				m.alertCopy(from, err)
			}
			m.log.Warn("copy of a journal interrupted", "machine", from.Name, "host", host, "err", err, "again in", wait)
			if !sleep(ctx, wait) {
				return
			}
			wait = min(2*wait, 20*m.backoff)
		}
	}
}

func (m *Manager) alertCopy(p owner, err error) {
	if m.CopyAlert != nil {
		m.CopyAlert(p.UUID, p.Name, err)
	}
}

// endCopy stops the sending and waits for its end.
func (m *Manager) endCopy(p *protection) {
	m.mu.Lock()
	if p.stopCopy != nil {
		p.stopCopy()
		p.stopCopy = nil
	}
	done, from := p.copyDone, m.owner(p)
	m.mu.Unlock()
	if done != nil {
		<-done
	}
	m.alertCopy(from, nil)
}

// startCopy begins, changes or ends the sending of a protection. Under mu.
func (m *Manager) startCopy(p *protection) {
	if p.stopCopy != nil {
		p.stopCopy()
		p.stopCopy, p.copy = nil, CopyInfo{}
	}
	if m.ctx == nil || m.ctx.Err() != nil || m.Members == nil || p.CopyTo == "" || p.From != "" {
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	done, before := make(chan struct{}), p.copyDone
	p.stopCopy, p.copyDone = cancel, done
	m.wg.Add(1)
	go func(host, pool string) {
		defer m.wg.Done()
		defer close(done)
		if before != nil {
			<-before
		}
		m.ship(ctx, p, host, pool)
	}(p.CopyTo, p.CopyPool)
}

// ---- The side that keeps the copy -----------------------------------------------------------

// incoming is a copy that is being written.
type incoming struct {
	mu   sync.Mutex // held by the stream
	j    *Journal
	stop context.CancelFunc
}

func (m *Manager) copyDir(pool, uuid string) (string, error) {
	pools, err := m.host.PoolFolders()
	if err != nil {
		return "", err
	}
	if !uuidRE.MatchString(uuid) {
		return "", invalidf("That is no machine.")
	}
	if pools[pool] == "" {
		return "", refusedf("There is no started directory or NFS pool called %s on %s.", pool, m.self)
	}
	return filepath.Join(pools[pool], folder, uuid), nil
}

func readMeta(dir string) (x meta, err error) {
	b, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err == nil {
		err = json.Unmarshal(b, &x)
	}
	return x, err
}

// copies are the folders of a machine's copied journals, oldest first.
func copiesIn(dir string) []string {
	var out []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if x, err := readMeta(filepath.Join(dir, e.Name())); genRE.MatchString(e.Name()) && err == nil && x.Copy {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// mayCopy refuses what would overwrite somebody's journal.
func (m *Manager) mayCopy(dir, uuid string) error {
	m.mu.Lock()
	p := m.ps[uuid]
	m.mu.Unlock()
	if p != nil && p.From != "" {
		return refusedf("%s has taken over the copy.", m.self)
	}
	if p != nil {
		return refusedf("%s keeps a journal of this machine itself.", m.self)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if genRE.MatchString(e.Name()) {
			if x, err := readMeta(filepath.Join(dir, e.Name())); err == nil && !x.Copy {
				return refusedf("That pool of %s has a journal of this machine already; if it is the same storage, a copy there would be lost with it.", m.self)
			}
		}
	}
	return nil
}

func (m *Manager) incoming(uuid string) *incoming {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.in == nil {
		m.in = map[string]*incoming{}
	}
	c := m.in[uuid]
	if c == nil {
		c = &incoming{}
		m.in[uuid] = c
	}
	return c
}

// CopyHere says how far the copy on this host is.
func (m *Manager) CopyHere(pool, uuid string) (CopyState, error) {
	uuid = strings.ToLower(uuid)
	dir, err := m.copyDir(pool, uuid)
	if err != nil {
		return CopyState{}, err
	}
	if err := m.mayCopy(dir, uuid); err != nil {
		return CopyState{}, err
	}
	c := m.incoming(uuid)
	m.interrupt(c)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := m.stillIncoming(c, uuid, nil); err != nil {
		return CopyState{}, err
	}
	for _, d := range slices.Backward(copiesIn(dir)) {
		if c.j == nil || c.j.dir != d {
			if x, err := readMeta(d); err != nil || !x.BaseReady {
				continue
			}
			if c.j != nil {
				_ = c.j.Close()
				c.j = nil
			}
			j, err := Open(d, m.Options)
			if err != nil { // a copy can be made again
				m.log.Warn("copy of a journal cannot be read and is made again", "dir", d, "err", err)
				continue
			}
			c.j = j
		}
		if err := c.j.Sync(); err != nil {
			_ = c.j.Close()
			c.j = nil
			continue
		}
		return c.j.copyState(), nil
	}
	return CopyState{}, nil
}

// stillIncoming refuses a copy that was taken over or deleted while the caller waited for it.
func (m *Manager) stillIncoming(c *incoming, uuid string, stop context.CancelFunc) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx == nil || m.ctx.Err() != nil {
		return refusedf("The journals of %s are not ready yet.", m.self)
	}
	if m.in[uuid] != c {
		return refusedf("The copy has just been taken over or deleted.")
	}
	c.stop = stop
	return nil
}

func (j *Journal) copyState() CopyState {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := CopyState{Journal: j.meta.ID, Seq: j.seq, TS: j.ts, Until: j.until}
	if k := len(j.meta.Memories) - 1; k >= 0 {
		st.Memory = j.meta.Memories[k].Seq
	}
	return st
}

// interrupt ends a stream whose sender has come back with a new one.
func (m *Manager) interrupt(c *incoming) {
	m.mu.Lock()
	if c.stop != nil {
		c.stop()
	}
	m.mu.Unlock()
}

// TakeCopy writes what another host sends of a machine's journal. Reads from what in answers
// have to end when its ctx does.
func (m *Manager) TakeCopy(ctx context.Context, pool, uuid string, in func(ctx context.Context) io.Reader) (CopyState, error) {
	uuid = strings.ToLower(uuid)
	dir, err := m.copyDir(pool, uuid)
	if err != nil {
		return CopyState{}, err
	}
	if err := m.mayCopy(dir, uuid); err != nil {
		return CopyState{}, err
	}
	c := m.incoming(uuid)
	m.interrupt(c)
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := m.stillIncoming(c, uuid, cancel); err != nil {
		return CopyState{}, err
	}
	var from owner
	beat := func() {
		from.Beat = time.Now().UnixNano()
		b, _ := json.Marshal(from)
		if err := atomicfile.Write(filepath.Join(dir, "owner.json"), b, 0o600); err != nil {
			m.log.Debug("journal owner not written", "machine", from.Name, "err", err)
		}
	}
	err = take(ctx, in(ctx), func(x hello) (*Journal, error) {
		if x.From.UUID != uuid || x.From.ID == m.id || !genRE.MatchString(x.Name) || !journalID.MatchString(x.Journal) {
			return nil, invalidf("The other host sends something else.")
		}
		if err := x.From.Settings.check(); err != nil {
			return nil, err
		}
		if o, err := readOwner(dir); err == nil && o.ID != x.From.ID && len(copiesIn(dir)) > 0 {
			return nil, refusedf("%s has a copy of this machine's journal from %s. Take it over or delete it first.", m.self, o.Host)
		}
		from = x.From
		from.Settings.Pool, from.Settings.CopyTo, from.Settings.CopyPool = pool, "", ""
		o := m.Options
		o.Keep, o.MaxBytes = time.Duration(from.Settings.KeepHours)*time.Hour, int64(from.Settings.MaxGiB)<<30
		if !x.Everything {
			if c.j == nil || c.j.meta.ID != x.Journal {
				return nil, refusedf("The copy is not where the other host thinks. It is tried again.")
			}
			c.j.SetLimits(o.Keep, o.MaxBytes, o.MinFree)
			beat()
			return c.j, nil
		}
		if c.j != nil {
			_ = c.j.Close()
			c.j = nil
		}
		// Attempts that were not finished are of no use.
		for _, d := range copiesIn(dir) {
			if y, err := readMeta(d); err == nil && (!y.BaseReady || y.ID == x.Journal) {
				if err := os.RemoveAll(d); err != nil {
					return nil, err
				}
			}
		}
		j, err := createCopy(filepath.Join(dir, x.Name), x.Journal, x.Disks, o)
		if err != nil {
			return nil, err
		}
		c.j = j
		beat()
		return j, nil
	}, beat)
	if c.j == nil {
		return CopyState{}, err
	}
	if err == nil {
		err = c.j.Sync()
	}
	if err == nil && c.j.Started() {
		m.expireCopies(dir, c.j, from.Settings.KeepHours)
		return c.j.copyState(), nil
	}
	if jerr := c.j.Err(); jerr != nil {
		err = jerr
	}
	_ = c.j.Close()
	c.j = nil
	return CopyState{}, err
}

var journalID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func createCopy(dir, id string, disks []Disk, o Options) (*Journal, error) {
	if free, ok := freeBytes(filepath.Dir(filepath.Dir(filepath.Dir(dir)))); ok && free < o.MinFree {
		return nil, refusedf("The pool for the copy is almost full.")
	}
	j, err := Create(dir, disks, o)
	if err != nil {
		return nil, err
	}
	if err := j.Close(); err != nil {
		return nil, err
	}
	j.meta.ID, j.meta.Copy = id, true
	if err := j.save(); err != nil {
		return nil, err
	}
	return Open(dir, o)
}

// expireCopies deletes what is left of earlier journals once it is older than what is kept.
func (m *Manager) expireCopies(dir string, now *Journal, keepHours int) {
	for _, d := range copiesIn(dir) {
		x, err := readMeta(d)
		if d == now.dir || err != nil {
			continue
		}
		st, err := os.Stat(d)
		if newest, _ := filepath.Glob(filepath.Join(d, "*.seg")); len(newest) > 0 {
			slices.Sort(newest)
			st, err = os.Stat(newest[len(newest)-1])
		}
		if err == nil && (!x.BaseReady || time.Since(st.ModTime()) > time.Duration(keepHours)*time.Hour) {
			if err := os.RemoveAll(d); err != nil {
				m.log.Warn("old copy of a journal not deleted", "dir", d, "err", err)
			}
		}
	}
}

// release ends the writing of a copy, for good: its sender is refused from then on if the
// caller has made the journal somebody else's.
func (m *Manager) release(uuid string) {
	m.mu.Lock()
	c := m.in[uuid]
	delete(m.in, uuid)
	if c != nil && c.stop != nil {
		c.stop()
	}
	m.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.j != nil {
		_ = c.j.Close()
		c.j = nil
	}
}

func (m *Manager) releaseAll() {
	m.mu.Lock()
	all := slices.Collect(maps.Keys(m.in))
	m.mu.Unlock()
	for _, uuid := range all {
		m.release(uuid)
	}
}

// own makes copies ordinary journals of this host.
func own(dir string) error {
	for _, d := range copiesIn(dir) {
		x, err := readMeta(d)
		if err != nil {
			return err
		}
		if !x.BaseReady {
			if err := os.RemoveAll(d); err != nil {
				return err
			}
			continue
		}
		x.Copy = false
		b, err := json.MarshalIndent(&x, "", " ")
		if err != nil {
			return err
		}
		if err := atomicfile.Write(filepath.Join(d, metaFile), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// DeleteCopy deletes the copy another host keeps here. asked: by that host itself; otherwise
// the copy must not be written any more.
func (m *Manager) DeleteCopy(ctx context.Context, pool, uuid string, asked bool) error {
	uuid = strings.ToLower(uuid)
	dir, err := m.copyDir(pool, uuid)
	if err != nil {
		return err
	}
	if err := m.mayCopy(dir, uuid); err != nil {
		return err
	}
	if len(copiesIn(dir)) == 0 {
		return &said{ErrNotFound, "There is no such copy."}
	}
	if !asked {
		was, err := readOwner(dir)
		if err != nil {
			return err
		}
		if !sleep(ctx, 4*m.beatEvery) {
			return ctx.Err()
		}
		if now, err := readOwner(dir); err != nil || now.Beat != was.Beat {
			return refusedf("%s still writes this copy. Switch it off there first.", was.Host)
		}
	}
	m.release(uuid)
	return os.RemoveAll(dir)
}
