package journal

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"sync"
)

// Extent is a run of bytes of a disk.
type Extent struct{ Offset, Length int64 }

// The index of a view says which record has the newest bytes of a place. It is cut into chunks
// of the disk, so adding a record moves only its neighbours.
const chunkSize = 4 << 20

// piece is a part of a chunk whose bytes are in the log (pos >= 0) or zeros (pos < 0).
type piece struct {
	rel, n uint32
	seg    int32
	skip   uint32 // where in the record's payload it starts
	pos    int64  // of the record in its segment
}

type index map[int64][]piece

// put lays a range on top of what is there.
func (x index) put(off, n int64, seg int32, pos int64) {
	for done := int64(0); done < n; {
		c, rel := (off+done)/chunkSize, (off+done)%chunkSize
		k := min(chunkSize-rel, n-done)
		p := piece{rel: uint32(rel), n: uint32(k), seg: seg, pos: pos}
		if pos >= 0 {
			p.skip = uint32(done)
		}
		x[c] = lay(x[c], p)
		done += k
	}
}

func lay(ps []piece, p piece) []piece {
	end := p.rel + p.n
	i := sort.Search(len(ps), func(i int) bool { return ps[i].rel+ps[i].n > p.rel })
	k := i
	var before, after []piece
	for ; k < len(ps) && ps[k].rel < end; k++ {
		o := ps[k]
		if o.rel < p.rel {
			l := o
			l.n = p.rel - o.rel
			before = append(before, l)
		}
		if o.rel+o.n > end {
			r := o
			r.rel, r.n = end, o.rel+o.n-end
			if o.pos >= 0 {
				r.skip = o.skip + end - o.rel
			}
			after = append(after, r)
		}
	}
	return slices.Replace(ps, i, k, append(append(before, p), after...)...)
}

// each calls f for the parts of a range in order; p is nil where the index has nothing.
func (x index) each(off, n int64, f func(off, n int64, p *piece) error) error {
	for end := off + n; off < end; {
		c := off / chunkSize
		stop := min(end, (c+1)*chunkSize)
		ps := x[c]
		i := sort.Search(len(ps), func(i int) bool { return int64(ps[i].rel+ps[i].n) > off%chunkSize })
		for off < stop {
			rel, k := off-c*chunkSize, stop-off
			var p *piece
			if i < len(ps) {
				if at := int64(ps[i].rel); at > rel {
					k = min(k, at-rel)
				} else {
					q := ps[i]
					if q.pos >= 0 {
						q.skip += uint32(rel - at)
					}
					k = min(k, at+int64(q.n)-rel)
					p = &q
					i++
				}
			}
			if err := f(off, k, p); err != nil {
				return err
			}
			off += k
		}
	}
	return nil
}

// View is the disks as they were at one moment. It stays readable, and unchanged, while the
// journal goes on; as long as it is open the base is not moved past its moment.
type View struct {
	j     *Journal
	Seq   uint64
	disks []Disk
	bases []*os.File
	files []*os.File
	idx   []index

	mu    sync.Mutex
	cache map[recordAt]*list.Element
	order *list.List
	once  sync.Once
}

type recordAt struct {
	seg int32
	pos int64
}

type cached struct {
	at      recordAt
	payload []byte
}

const cacheRecords = 16

// view opens the state after record seq. The caller knows everything up to there is in the
// files.
func (j *Journal) view(seq uint64) (*View, error) {
	j.mu.Lock()
	if !j.meta.BaseReady {
		j.mu.Unlock()
		return nil, fmt.Errorf("%w: the first copy is not complete yet", ErrNoMoment)
	}
	if seq < max(j.meta.Horizon, j.meta.RollTo) || seq > j.seq {
		j.mu.Unlock()
		return nil, fmt.Errorf("%w: it is older than what is kept", ErrNoMoment)
	}
	v := &View{j: j, Seq: seq, disks: slices.Clone(j.meta.Disks), bases: j.bases, cache: map[recordAt]*list.Element{}, order: list.New()}
	var src []segment
	var err error
	for _, s := range j.segs {
		if s.empty() || s.first > seq || s.last <= j.meta.Horizon {
			continue
		}
		var f *os.File
		if f, err = os.Open(s.path); err != nil {
			break
		}
		v.files = append(v.files, f)
		src = append(src, *s)
	}
	if err == nil {
		j.views[v] = struct{}{}
	}
	j.mu.Unlock()
	if err != nil {
		v.closeFiles()
		return nil, err
	}
	for range v.disks {
		v.idx = append(v.idx, index{})
	}
	for i := range src {
		headers, err := j.headersOf(&src[i])
		if err == nil {
			err = eachHeader(headers, func(h header, pos int64) error {
				if h.seq > seq || h.kind.mark() {
					return nil
				}
				if int(h.disk) >= len(v.idx) || h.off+h.n > v.disks[h.disk].Size {
					return fmt.Errorf("%w: a record outside the disks", ErrDamaged)
				}
				if h.kind == recZero {
					pos = -1
				}
				v.idx[h.disk].put(h.off, h.n, int32(i), pos)
				return nil
			})
		}
		if err != nil {
			_ = v.Close()
			return nil, err
		}
	}
	return v, nil
}

// headersOf are a segment's headers: from memory, its index file or, without one, its records.
func (j *Journal) headersOf(s *segment) ([]byte, error) {
	if !s.sealed {
		return s.headers, nil
	}
	if full, err := readIndex(s.path, true); err == nil {
		return full.headers, nil
	}
	full, torn, err := scanSegment(s.path, j.meta.ID, s.first)
	if err != nil {
		return nil, err
	}
	if torn || full.last != s.last {
		return nil, fmt.Errorf("%w: %s", ErrDamaged, s.path)
	}
	return full.headers, nil
}

// Disks of the view, in the order ReadDisk counts them.
func (v *View) Disks() []Disk { return v.disks }

// record answers a record's payload after checking it.
func (v *View) record(at recordAt) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if e := v.cache[at]; e != nil {
		v.order.MoveToFront(e)
		return e.Value.(*cached).payload, nil
	}
	raw := make([]byte, headerSize)
	f := v.files[at.seg]
	if _, err := f.ReadAt(raw, at.pos); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrDamaged, f.Name(), err)
	}
	var h header
	if err := h.decode(raw); err != nil {
		return nil, fmt.Errorf("%w: %s at %d", ErrDamaged, f.Name(), at.pos)
	}
	p := make([]byte, h.payload)
	if _, err := f.ReadAt(p, at.pos+headerSize); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrDamaged, f.Name(), err)
	}
	if checksum(p) != h.crc {
		return nil, fmt.Errorf("%w: the checksum of record %d in %s is wrong", ErrDamaged, h.seq, f.Name())
	}
	v.cache[at] = v.order.PushFront(&cached{at, p})
	if v.order.Len() > cacheRecords {
		last := v.order.Back()
		v.order.Remove(last)
		delete(v.cache, last.Value.(*cached).at)
	}
	return p, nil
}

// ReadDisk fills p from a disk at off.
func (v *View) ReadDisk(disk int, p []byte, off int64) (int, error) {
	if disk < 0 || disk >= len(v.idx) || off < 0 || off > v.disks[disk].Size {
		return 0, errors.New("outside the disk")
	}
	var end error
	if left := v.disks[disk].Size - off; int64(len(p)) > left {
		p, end = p[:left], io.EOF
	}
	err := v.idx[disk].each(off, int64(len(p)), func(at, n int64, q *piece) error {
		b := p[at-off : at-off+n]
		switch {
		case q == nil:
			return readBase(v.bases[disk], b, at)
		case q.pos < 0:
			clear(b)
		default:
			rec, err := v.record(recordAt{q.seg, q.pos})
			if err != nil {
				return err
			}
			if int(q.skip)+len(b) > len(rec) {
				return ErrDamaged
			}
			copy(b, rec[q.skip:])
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(p), end
}

func readBase(f *os.File, p []byte, off int64) error {
	n, err := f.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	clear(p[n:])
	return nil
}

// Disk is one disk of the view as a reader.
func (v *View) Disk(i int) io.ReaderAt { return diskOf{v, i} }

type diskOf struct {
	v *View
	i int
}

func (d diskOf) ReadAt(p []byte, off int64) (int, error) { return d.v.ReadDisk(d.i, p, off) }

// Walk hands every part of a disk that is not empty to f, in order.
func (v *View) Walk(ctx context.Context, disk int, f func(off int64, p []byte) error) error {
	size := v.disks[disk].Size
	runs, err := dataRuns(v.bases[disk], size)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	r := 0
	for c := int64(0); c*chunkSize < size; c++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		from, to := c*chunkSize, min(size, (c+1)*chunkSize)
		for r < len(runs) && runs[r].Offset+runs[r].Length <= from {
			r++
		}
		inLog := slices.ContainsFunc(v.idx[disk][c], func(p piece) bool { return p.pos >= 0 })
		if !inLog && (r == len(runs) || runs[r].Offset >= to) {
			continue
		}
		for at := from; at < to; at += int64(len(buf)) {
			b := buf[:min(int64(len(buf)), to-at)]
			if _, err := v.ReadDisk(disk, b, at); err != nil {
				return err
			}
			const block = 64 << 10
			for i := 0; i < len(b); {
				if isZero(b[i:min(len(b), i+block)]) {
					i += block
					continue
				}
				k := i
				for k < len(b) && !isZero(b[k:min(len(b), k+block)]) {
					k += block
				}
				k = min(k, len(b))
				if err := f(at+int64(i), b[i:k]); err != nil {
					return err
				}
				i = k
			}
		}
	}
	return nil
}

func (v *View) closeFiles() {
	for _, f := range v.files {
		_ = f.Close()
	}
}

// Close lets the journal move on past this moment.
func (v *View) Close() error {
	v.once.Do(func() {
		v.j.mu.Lock()
		delete(v.j.views, v)
		v.j.mu.Unlock()
		v.closeFiles()
	})
	return nil
}
