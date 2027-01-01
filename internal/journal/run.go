package journal

import (
	"errors"
	"math"
	"sync"
	"time"
)

// Run is one uninterrupted stretch of changes from a machine: first everything (or what
// changed), then Ready or Point, then what it writes. Once a write could not be taken nothing
// after it is.
type Run struct {
	j     *Journal
	fresh bool

	mu    sync.RWMutex // held to write by who ends the run
	err   error
	ready bool
	ended chan struct{}
}

// Begin starts a run and ends the one before. everything: all blocks come again, and only those
// that differ are kept.
func (j *Journal) Begin(everything bool) (*Run, error) {
	j.mu.Lock()
	old := j.run
	j.mu.Unlock()
	if old != nil {
		old.Lost("a new run began")
	}
	r := &Run{j: j, ended: make(chan struct{})}
	if err := j.ask(&item{kind: itBegin, full: everything, at: j.opt.now()}); err != nil {
		return nil, err
	}
	j.mu.Lock()
	r.fresh = j.phase == fresh
	j.run = r
	j.mu.Unlock()
	return r, nil
}

// Fresh: this is the first copy.
func (r *Run) Fresh() bool { return r.fresh }

func (r *Run) end(err error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return false
	}
	r.err = err
	close(r.ended)
	r.j.mu.Lock()
	if r.j.run == r {
		r.j.run = nil
	}
	r.j.mu.Unlock()
	return true
}

func (r *Run) push(it *item) error {
	r.mu.RLock()
	if r.err != nil {
		defer r.mu.RUnlock()
		return r.err
	}
	stall := r.j.opt.Stall
	if !r.ready {
		// The copy itself may wait: its speed follows how full the queue is.
		stall = max(stall, 10*time.Second)
	}
	err := r.j.push(it, false, stall)
	r.mu.RUnlock()
	if err != nil {
		r.lost(err)
	}
	return err
}

func (r *Run) check(disk int, off, n int64) error {
	if d := r.j.meta.Disks; disk < 0 || disk >= len(d) || off < 0 || n < 0 || off > d[disk].Size-n {
		return errors.New("outside the disk")
	}
	return nil
}

// Write takes p over. When it returns, everything written later comes after it.
func (r *Run) Write(at time.Time, disk int, off int64, p []byte) error {
	if err := r.check(disk, off, int64(len(p))); err != nil || len(p) == 0 {
		return err
	}
	return r.push(&item{kind: itWrite, disk: disk, off: off, data: p, at: at})
}

// Zero makes a range zeros.
func (r *Run) Zero(at time.Time, disk int, off, n int64) error {
	if err := r.check(disk, off, n); err != nil || n == 0 {
		return err
	}
	return r.push(&item{kind: itZero, disk: disk, off: off, n: n, at: at})
}

// Ready: the disks are the machine's now, and from here on every moment is whole. It returns
// once the journal says so itself: nobody is told "protected" before that.
func (r *Run) Ready(at time.Time) error {
	if err := r.push(&item{kind: itReady, at: at}); err != nil {
		return err
	}
	if err := r.j.flush(); err != nil {
		return err
	}
	r.mu.Lock()
	r.ready = true
	r.mu.Unlock()
	return nil
}

// Point: the disks are now what the machine's were at that moment. The run is over.
func (r *Run) Point(at time.Time) error {
	if err := r.push(&item{kind: itPoint, at: at}); err != nil {
		return err
	}
	if err := r.j.flush(); err != nil {
		return err
	}
	r.end(errEnded)
	return nil
}

// Define keeps the machine's definition for the moments from here on.
func (r *Run) Define(xml string) error { return r.push(&item{kind: itXML, text: xml}) }

// Lost ends the run: the machine is off, or the way to it is gone.
func (r *Run) Lost(reason string) { r.lost(errors.New(reason)) }

func (r *Run) lost(err error) {
	if !r.end(err) {
		return
	}
	s := err.Error()
	_ = r.j.push(&item{kind: itLost, text: s[:min(len(s), 500)], at: r.j.opt.now()}, true, 0)
}

// Ended is closed when the run is over; Err says why.
func (r *Run) Ended() <-chan struct{} { return r.ended }

func (r *Run) Err() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.err
}

// Backlog is how full the queue is, 0 to 1.
func (r *Run) Backlog() float64 {
	r.j.mu.Lock()
	defer r.j.mu.Unlock()
	return math.Min(1, float64(r.j.queued)/float64(r.j.opt.QueueBytes))
}
