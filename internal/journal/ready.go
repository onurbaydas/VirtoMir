package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A machine kept ready to run on: every few seconds or minutes its memory is saved together
// with what its disks got since the last time, at one moment. Made from that, a machine does not
// start like after a power cut; it goes on where it was. This is what libvirt allows of keeping
// a second machine in step with the first one.

// Ready keeps disks and memory of one moment, every IntervalSeconds.
const Ready = "ready"

// memory is the machine's memory at record Seq, in a file next to the log.
type memory struct {
	Seq   uint64    `json:"seq"`
	At    time.Time `json:"at"`
	File  string    `json:"file"`
	Bytes int64     `json:"bytes"`
}

// keepMemories: the newest, and the one before while the newest is still on its way to a copy.
const keepMemories = 2

const memoryPattern = "memory-*.sav"

func (j *Journal) memoryFile() string {
	return filepath.Join(j.dir, strings.Replace(memoryPattern, "*", newID(6), 1))
}

// remember says that file holds the memory of the newest state.
func (j *Journal) remember(file string, at time.Time) error {
	seq, err := j.flushed()
	if err != nil {
		return err
	}
	return j.addMemory(memory{Seq: seq, At: at.UTC(), File: filepath.Base(file)})
}

func (j *Journal) addMemory(x memory) error {
	f, err := os.Open(filepath.Join(j.dir, x.File))
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return err
	}
	x.Bytes = st.Size()
	j.mu.Lock()
	defer j.mu.Unlock()
	all := append(slices.Clone(j.meta.Memories), x)
	old := all[:max(0, len(all)-keepMemories)]
	was := j.meta.Memories
	j.meta.Memories = slices.Clone(all[len(old):])
	if err := j.save(); err != nil {
		j.meta.Memories = was
		return err
	}
	for _, o := range old {
		_ = os.Remove(filepath.Join(j.dir, filepath.Base(o.File)))
	}
	return nil
}

// newestMemory is the last one whose disks are still there.
func (j *Journal) newestMemory() (memory, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if k := len(j.meta.Memories) - 1; k >= 0 && j.meta.Memories[k].Seq >= max(j.meta.Horizon, j.meta.RollTo) {
		return j.meta.Memories[k], true
	}
	return memory{}, false
}

// dropStrayMemories deletes files a crash left behind. Only when the journal is opened.
func (j *Journal) dropStrayMemories() {
	files, _ := filepath.Glob(filepath.Join(j.dir, memoryPattern+"*"))
	for _, f := range files {
		if !slices.ContainsFunc(j.meta.Memories, func(m memory) bool { return m.File == filepath.Base(f) }) {
			_ = os.Remove(f)
		}
	}
}

// ready saves the machine again and again until something ends it.
func (m *Manager) ready(ctx context.Context, p *protection, j *Journal, x Machine) (err error) {
	if x.NoMemory != "" {
		return errors.New(x.NoMemory)
	}
	m.mu.Lock()
	every := time.Duration(p.IntervalSeconds) * time.Second
	m.mu.Unlock()
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
		defer cancel()
		if e := m.host.Uncapture(c, x.UUID); e != nil {
			m.log.Error("a machine still writes into the extra images of its protection", "machine", x.Name, "err", e)
			if err == nil || ctx.Err() != nil {
				err = e
			}
		}
	}()
	m.set(p, StateCopying, nil)
	for {
		began := time.Now()
		file := j.memoryFile()
		last, _ := j.newestMemory()
		if free, ok := freeBytes(j.dir); ok && free < last.Bytes+j.minFree() {
			return fmt.Errorf("%w: the machine's memory does not fit into pool %s any more", ErrNoSpace, p.Pool)
		}
		var at time.Time
		if err := m.host.Capture(ctx, x.UUID, file, func(c ChangeSet) error {
			at = c.At
			return takeChanges(ctx, j, x, c)
		}); err != nil {
			_ = os.Remove(file)
			return err
		}
		if err := j.remember(file, at); err != nil {
			_ = os.Remove(file)
			return err
		}
		m.set(p, StateBetween, nil)
		m.alert(p, nil)
		m.expire(p)
		for {
			left := every - time.Since(began)
			if !sleep(ctx, max(m.tickEvery/2, min(left, 3*m.tickEvery))) {
				return ctx.Err()
			}
			now, err := m.host.JournalMachine(x.UUID)
			if err != nil {
				return err
			}
			if !now.Running {
				return errOff
			}
			if !slices.EqualFunc(now.Disks, x.Disks, func(a, b MachineDisk) bool { return a.Disk == b.Disk }) {
				return nil // other disks: begin again
			}
			x.XML = now.XML
			if left <= 0 {
				break
			}
		}
	}
}

// takeChanges writes one state of the disks into the journal.
func takeChanges(ctx context.Context, j *Journal, x Machine, c ChangeSet) (err error) {
	run, err := j.Begin(!c.Incremental)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			run.Lost("reading the changes failed")
		}
	}()
	if run.Fresh() && c.Incremental {
		return errors.New("the journal has nothing to add changes to")
	}
	if err := run.Define(x.XML); err != nil {
		return err
	}
	for i, d := range x.Disks {
		if err := c.Each(d.Target, func(off int64, b []byte) error {
			return errors.Join(ctx.Err(), run.Write(time.Now(), i, off, slices.Clone(b)))
		}, func(off, n int64) error { return run.Zero(time.Now(), i, off, n) }); err != nil {
			return err
		}
	}
	return errors.Join(run.Point(c.At), j.Sync())
}

// RunOn makes the lost machine of a journal that was taken over again, and lets it go on from
// its last saved memory.
func (m *Manager) RunOn(ctx context.Context, uuid, pool string, report func(string)) (notes []string, err error) {
	m.mu.Lock()
	p, err := m.get(uuid)
	var gens []*generation
	if err == nil {
		gens = slices.Clone(p.gens)
	}
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if _, err := m.host.JournalMachine(p.UUID); err == nil {
		return nil, refusedf("%s is on this host already.", p.Name)
	}
	for _, g := range slices.Backward(gens) {
		x, ok := g.j.newestMemory()
		if !ok {
			continue
		}
		if _, notes, err = m.MakeMachine(ctx, p.UUID, x.At, NewMachine{Name: p.Name, Pool: pool, KeepIdentity: true}, report); err != nil {
			return nil, err
		}
		report("Loading its memory…")
		more, err := m.host.RunOn(ctx, p.UUID, filepath.Join(g.j.dir, x.File))
		return append(notes, more...), err
	}
	return nil, refusedf("This journal has no memory of %s. Make the machine from it instead; it starts as after a power cut.", p.Name)
}

// ---- To another host ------------------------------------------------------------------------

// memory sends the newest memory if the other side lacks it and has its disks.
func (s *shipment) memory(ctx context.Context, w sender, upTo uint64) error {
	x, ok := s.j.newestMemory()
	if !ok || x.Seq <= s.to.Memory || x.Seq > upTo {
		return nil
	}
	f, err := os.Open(filepath.Join(s.j.dir, filepath.Base(x.File)))
	if errors.Is(err, os.ErrNotExist) { // there is a newer one
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, maxPayload)
	for off := int64(0); ; {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			if err := errors.Join(ctx.Err(), w.send(header{kind: recMemory, off: off, n: int64(n)}, buf[:n])); err != nil {
				return err
			}
			off += int64(n)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			if off != x.Bytes {
				return fmt.Errorf("the saved memory has %d bytes instead of %d", off, x.Bytes)
			}
			break
		}
		if err != nil {
			return err
		}
	}
	s.to.Memory = x.Seq
	return w.json(recRemember, x)
}

// memoryIn is a memory on its way in.
type memoryIn struct {
	f *os.File
	n int64
}

func (in *memoryIn) close() {
	if in.f != nil {
		_ = in.f.Close()
		_ = os.Remove(in.f.Name())
		in.f, in.n = nil, 0
	}
}

func (in *memoryIn) write(j *Journal, off int64, p []byte) error {
	if off == 0 {
		in.close()
		f, err := os.OpenFile(j.memoryFile()+".part", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		in.f = f
	}
	if in.f == nil || off != in.n {
		return errors.New("the stream is damaged")
	}
	if off%(1<<30) < int64(len(p)) { // now and then
		if free, ok := freeBytes(j.dir); ok && free < j.minFree() {
			return ErrNoSpace
		}
	}
	n, err := in.f.Write(p)
	in.n += int64(n)
	return err
}

func (in *memoryIn) done(j *Journal, raw []byte) error {
	var x memory
	if err := json.Unmarshal(raw, &x); err != nil {
		return err
	}
	if in.f == nil || in.n != x.Bytes {
		return errors.New("the stream is damaged")
	}
	if seq, err := j.flushed(); err != nil || x.Seq > seq {
		return errors.Join(err, errors.New("the memory came before its disks"))
	}
	part := in.f.Name()
	x.File = strings.TrimSuffix(filepath.Base(part), ".part")
	if err := os.Rename(part, filepath.Join(j.dir, x.File)); err != nil {
		return err
	}
	_ = in.f.Close()
	in.f, in.n = nil, 0
	return j.addMemory(x)
}
