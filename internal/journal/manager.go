package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

var (
	// ErrNotFound: no such protection, bookmark or journal.
	ErrNotFound = errors.New("not found")
	// ErrInvalid: the request is wrong; the message says what to change.
	ErrInvalid = errors.New("invalid")
	// ErrRefused: not now, or not like this.
	ErrRefused = errors.New("refused")
)

// said is an error for the user that is one of the above.
type said struct {
	kind error
	msg  string
}

func (e *said) Error() string        { return e.msg }
func (e *said) Is(target error) bool { return target == e.kind }

func invalidf(f string, a ...any) error { return &said{ErrInvalid, fmt.Sprintf(f, a...)} }
func refusedf(f string, a ...any) error { return &said{ErrRefused, fmt.Sprintf(f, a...)} }

// Machine is what the manager has to know of one.
type Machine struct {
	UUID, Name string
	Running    bool
	XML        string
	Disks      []MachineDisk
	// Why says what makes protecting it impossible; "" when it is possible.
	Why string
	// Qcow2: every disk is one, so what changes can be recorded for interval mode.
	Qcow2 bool
	// NoMemory says why its memory cannot be kept along with its disks; "" when it can.
	NoMemory string
}

// MachineDisk is a writable disk.
type MachineDisk struct {
	Disk
	Path string
	Used int64
}

// Target is where QEMU reaches the journal.
type Target struct {
	Host, Port, Export string
}

// Mirror is the state of a disk's copy job.
type Mirror struct {
	// Ours: into a journal. Other: somebody else copies this disk.
	Ours, Other bool
	Ready       bool
	Done, Total int64
}

// ChangeSet is a machine's disks at one moment, or what changed since an earlier one.
type ChangeSet struct {
	At          time.Time
	Incremental bool
	// Each calls data or zero for every part of a disk, in order.
	Each func(target string, data func(off int64, p []byte) error, zero func(off, n int64) error) error
}

// DiskWriter takes the contents of a new machine's disk. Parts not written are zeros.
type DiskWriter func(off int64, p []byte) error

// NewMachine is a machine to make of a moment.
type NewMachine struct {
	Name     string            `json:"name"`
	Pool     string            `json:"pool"`
	Networks map[string]string `json:"networks,omitempty"`
	// KeepIdentity keeps UUID and MAC addresses: only when the original will not run again.
	KeepIdentity bool `json:"keepIdentity,omitempty"`
	// Disconnected leaves its network adapters unplugged, for a look next to the original.
	Disconnected bool `json:"disconnected,omitempty"`
}

// Image is a disk's image before or after it was exchanged.
type Image struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	Format string `json:"format"`
}

// Host controls the machines of this host (implemented by *virt.Client).
type Host interface {
	JournalMachine(uuid string) (Machine, error)
	// StartMirror copies a disk to t and from then on every write, before the guest learns that
	// it is done. rate limits the copy, not the writes.
	StartMirror(uuid, disk string, t Target, rate int64) error
	MirrorState(uuid, disk string) (Mirror, error)
	MirrorRate(uuid, disk string, rate int64) error
	// StopMirror ends the copy into a journal and leaves any other alone.
	StopMirror(uuid, disk string) error
	// Changes opens the disks as they are now. from is what an earlier call returned; when f
	// fails it stays the one to go on from.
	Changes(ctx context.Context, uuid, from string, f func(ChangeSet) error) (next string, err error)
	// PoolFolders are the started pools that are folders, by name.
	PoolFolders() (map[string]string, error)
	MakeMachine(ctx context.Context, xml string, disks []Disk, n NewMachine, fill func(i int, w DiskWriter) error) (uuid string, notes []string, err error)
	// SwapDisks points a machine that is off at new images, made by create, and answers the old
	// ones, which stay.
	SwapDisks(ctx context.Context, uuid string, disks []Disk, create func(i int, path string) error) ([]Image, error)
	// Capture saves the memory of a running machine in file and hands f its disks as they are at
	// the same moment: whole the first time, then what changed since the last time. The machine
	// goes on meanwhile, writing into extra images.
	Capture(ctx context.Context, uuid, file string, f func(ChangeSet) error) error
	// Uncapture brings what is in the extra images back into the machine's own ones.
	Uncapture(ctx context.Context, uuid string) error
	// RunOn starts a machine that is off with a saved memory.
	RunOn(ctx context.Context, uuid, file string) (notes []string, err error)
	// PointDisks makes the machine use these images and answers those it used.
	PointDisks(uuid string, images []Image) ([]Image, error)
}

// Modes of a protection.
const (
	Continuous = "continuous" // every write
	Interval   = "interval"   // a whole state every few minutes, from recorded changes
)

// Settings of a protection.
type Settings struct {
	Mode      string `json:"mode"`
	Pool      string `json:"pool"`
	KeepHours int    `json:"keepHours"`
	MaxGiB    int    `json:"maxGiB"`
	// IntervalMinutes between two states in interval mode.
	IntervalMinutes int `json:"intervalMinutes"`
	// IntervalSeconds between two states with memory.
	IntervalSeconds int  `json:"intervalSeconds,omitempty"`
	Enabled         bool `json:"enabled"`
	// CopyTo is the cluster member that keeps a second copy, in its pool CopyPool. Empty: none.
	CopyTo   string `json:"copyTo,omitempty"`
	CopyPool string `json:"copyPool,omitempty"`
}

// Undo is the way back from going back in place.
type Undo struct {
	At     time.Time `json:"at"`     // when it was done
	Moment time.Time `json:"moment"` // where to
	Images []Image   `json:"images"`
}

type protection struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
	Settings
	Dir        string `json:"dir"`
	Checkpoint string `json:"checkpoint,omitempty"`
	Undo       *Undo  `json:"undo,omitempty"`
	// From: taken over from that host; its machine does not run here.
	From string `json:"from,omitempty"`

	gens   []*generation // oldest first
	cancel context.CancelFunc
	done   chan struct{}
	held   int
	state  string
	err    string
	retry  time.Time
	copied float64
	same   bool // journal and disks share one storage

	copy     CopyInfo // on another host (copy.go)
	stopCopy context.CancelFunc
	copyDone chan struct{}
}

// generation is a journal; a machine gets a new one when its disks change.
type generation struct {
	dir string
	j   *Journal
}

// States of a protection.
const (
	StateOff      = "off"      // the machine is off
	StateStarting = "starting" //
	StateCopying  = "copying"  // the first copy
	StateCompare  = "comparing"
	StateLive     = "live"
	StateBetween  = "between" // interval mode, until the next one
	StateWaiting  = "waiting" // after an error, until the next try
	StateHeld     = "held"    // a backup, a snapshot or a migration has the disks
	StateDisabled = "disabled"
)

// Manager keeps the protections of this host's machines.
type Manager struct {
	path string
	host Host
	self string // this host's name in journals on shared storage
	id   string
	log  *slog.Logger
	// Alert hears of a protection that fails, and with nil that it works (again).
	Alert func(uuid, name string, err error)
	// CopyAlert is the same for a copy on another host.
	CopyAlert func(uuid, name string, err error)
	// Options every journal starts from.
	Options Options
	// Members are the other hosts of the cluster; nil: there are none.
	Members Members

	tickEvery, beatEvery, backoff time.Duration

	mu  sync.Mutex
	ps  map[string]*protection
	ctx context.Context
	srv *Server
	wg  sync.WaitGroup
	in  map[string]*incoming // copies other hosts keep here, by machine
}

// OpenManager reads the protections from path. Run starts them.
func OpenManager(path, self string, host Host, log *slog.Logger) (*Manager, error) {
	m := &Manager{path: path, host: host, self: self, log: log, ps: map[string]*protection{}, tickEvery: time.Second, beatEvery: 5 * time.Second, backoff: 30 * time.Second,
		Options: Options{MinFree: 5 << 30}}
	if b, err := os.ReadFile(path + ".id"); err == nil && len(b) == 32 {
		m.id = string(b)
	} else {
		m.id = newID(16)
		if err := atomicfile.Write(path+".id", []byte(m.id), 0o600); err != nil {
			return m, err
		}
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	var list []*protection
	if err := json.Unmarshal(b, &list); err != nil {
		return m, atomicfile.Quarantine(path, err)
	}
	for _, p := range list {
		p.state = StateDisabled
		m.ps[p.UUID] = p
	}
	return m, nil
}

// save is called under mu.
func (m *Manager) save() error {
	list := make([]*protection, 0, len(m.ps))
	for _, p := range m.ps {
		list = append(list, p)
	}
	slices.SortFunc(list, func(a, b *protection) int { return strings.Compare(a.UUID, b.UUID) })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(m.path, b, 0o600)
}

func (m *Manager) options(p *protection) Options {
	o := m.Options
	o.Keep, o.MaxBytes = time.Duration(p.KeepHours)*time.Hour, int64(p.MaxGiB)<<30
	return o
}

// Run opens the journals and keeps the protections going until ctx ends; then the mirrors are
// stopped and everything is closed.
func (m *Manager) Run(ctx context.Context) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := Serve(l)
	defer srv.Close()
	m.mu.Lock()
	m.ctx, m.srv = ctx, srv
	for _, p := range m.ps {
		if m.beatOne(p) {
			m.openAll(p)
		}
		m.startLocked(p)
		m.startCopy(p)
	}
	m.mu.Unlock()
	t := time.NewTicker(m.beatEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		m.beat()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	m.wg.Wait()
	m.releaseAll()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.ps {
		for _, g := range p.gens {
			_ = g.j.Close()
		}
		p.gens = nil
	}
	m.ctx = nil
	return nil
}

var genRE = regexp.MustCompile(`^g[0-9]{14}$`)

// openAll opens every generation that is there. Under mu.
func (m *Manager) openAll(p *protection) {
	entries, err := os.ReadDir(p.Dir)
	if err != nil {
		p.err = "The journal cannot be read: " + err.Error()
		return
	}
	for _, e := range entries {
		dir := filepath.Join(p.Dir, e.Name())
		if !genRE.MatchString(e.Name()) || slices.ContainsFunc(p.gens, func(g *generation) bool { return g.dir == dir }) {
			continue
		}
		j, err := Open(dir, m.options(p))
		if err != nil {
			p.err = "A part of the journal cannot be read: " + err.Error()
			m.log.Error("journal not opened", "machine", p.Name, "dir", dir, "err", err)
			continue
		}
		p.gens = append(p.gens, &generation{dir, j})
	}
	slices.SortFunc(p.gens, func(a, b *generation) int { return strings.Compare(a.dir, b.dir) })
}

// startLocked starts a protection's loop if it should run. Under mu.
func (m *Manager) startLocked(p *protection) {
	switch {
	case m.ctx == nil || m.ctx.Err() != nil || p.cancel != nil:
		return
	case !p.Enabled:
		p.state = StateDisabled
		return
	case p.held > 0:
		p.state = StateHeld
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	p.cancel, p.done, p.state = cancel, make(chan struct{}), StateStarting
	m.wg.Add(1)
	go func(done chan struct{}) {
		defer m.wg.Done()
		defer close(done)
		m.loop(ctx, p)
	}(p.done)
}

// stop ends a protection's loop and waits for it.
func (m *Manager) stop(p *protection) {
	m.mu.Lock()
	cancel, done := p.cancel, p.done
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	m.mu.Lock()
	if p.done == done {
		p.cancel, p.done = nil, nil
	}
	m.mu.Unlock()
}

func (m *Manager) set(p *protection, state string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !p.Enabled { // taken over by another host just now
		return
	}
	p.state = state
	if p.err, p.retry = "", (time.Time{}); err != nil {
		p.err = err.Error()
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

var errOff = errors.New("the machine is off")

// loop keeps one machine protected. After a failure it tries again, later each time; the
// machine is never touched by a failure here.
func (m *Manager) loop(ctx context.Context, p *protection) {
	wait := m.backoff
	for ctx.Err() == nil {
		began := time.Now()
		err := m.cycle(ctx, p)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, errOff) {
			// A shutdown looks like a lost mirror first.
			if x, merr := m.host.JournalMachine(p.UUID); merr == nil && !x.Running {
				err = errOff
			}
		}
		switch {
		case errors.Is(err, errOff):
			m.set(p, StateOff, nil)
			m.alert(p, nil)
			if !sleep(ctx, 3*m.tickEvery) {
				return
			}
		case err != nil:
			if time.Since(began) > 10*m.backoff {
				wait = m.backoff
			}
			if errors.Is(err, ErrOverload) {
				wait = max(wait, 10*m.backoff)
			}
			m.set(p, StateWaiting, err)
			m.mu.Lock()
			p.retry = time.Now().Add(wait).UTC()
			m.mu.Unlock()
			m.log.Warn("continuous protection interrupted", "machine", p.Name, "err", err, "again in", wait)
			m.alert(p, err)
			if !sleep(ctx, wait) {
				return
			}
			wait = min(2*wait, 20*m.backoff)
		}
	}
}

func (m *Manager) alert(p *protection, err error) {
	if m.Alert != nil {
		m.Alert(p.UUID, p.Name, err)
	}
}

// cycle protects the machine until something ends it.
func (m *Manager) cycle(ctx context.Context, p *protection) error {
	x, err := m.host.JournalMachine(p.UUID)
	if err != nil {
		return err
	}
	if x.Why != "" {
		return errors.New(x.Why)
	}
	m.mu.Lock()
	mode := p.Mode
	m.mu.Unlock()
	if mode == Ready { // what a crash or a shutdown left
		if err := m.host.Uncapture(ctx, p.UUID); err != nil {
			return err
		}
	}
	if !x.Running {
		return errOff
	}
	m.mu.Lock()
	p.Name, p.same = x.Name, false
	for _, d := range x.Disks {
		p.same = p.same || sameDevice(p.Dir, d.Path)
	}
	m.mu.Unlock()
	j, err := m.current(p, x)
	if err != nil {
		return err
	}
	switch mode {
	case Interval:
		return m.interval(ctx, p, j, x)
	case Ready:
		return m.ready(ctx, p, j, x)
	}
	return m.continuous(ctx, p, j, x)
}

// current is the journal that fits the machine's disks; a new one is begun when they changed or
// the last one is broken.
func (m *Manager) current(p *protection, x Machine) (*Journal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := os.Stat(p.Dir); err != nil { // never made here: an NFS pool may not be mounted
		return nil, fmt.Errorf("the journal's folder in pool %s cannot be reached: %w", p.Pool, err)
	}
	if !m.beatOne(p) {
		return nil, context.Canceled
	}
	if len(p.gens) == 0 {
		m.openAll(p)
	}
	disks := make([]Disk, len(x.Disks))
	var need int64
	for i, d := range x.Disks {
		disks[i] = d.Disk
		need += d.Used
	}
	if k := len(p.gens) - 1; k >= 0 {
		g := p.gens[k]
		err := g.j.Err()
		if err != nil { // after a failed write: what is in the files counts
			_ = g.j.Close()
			j, oerr := Open(g.dir, m.options(p))
			if oerr != nil {
				m.log.Error("journal not opened again", "machine", p.Name, "err", oerr)
				p.gens = p.gens[:k]
			} else {
				g.j = j
			}
			if errors.Is(err, ErrDamaged) || oerr != nil {
				disks = append([]Disk{}, disks...)
				return m.begin(p, disks, need)
			}
		}
		if slices.Equal(g.j.meta.Disks, disks) {
			return g.j, nil
		}
	}
	return m.begin(p, disks, need)
}

// begin makes a new generation. Under mu.
func (m *Manager) begin(p *protection, disks []Disk, need int64) (*Journal, error) {
	if free, ok := freeBytes(p.Dir); ok && free < need+m.Options.MinFree {
		return nil, fmt.Errorf("the first copy needs about %d GiB and pool %s has %d GiB free", (need+m.Options.MinFree)>>30+1, p.Pool, free>>30)
	}
	var dir string
	for at := time.Now().UTC(); ; at = at.Add(time.Second) {
		dir = filepath.Join(p.Dir, at.Format("g20060102150405"))
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	j, err := Create(dir, disks, m.options(p))
	if err != nil {
		return nil, err
	}
	p.gens = append(p.gens, &generation{dir, j})
	p.Checkpoint = ""
	return j, m.save()
}

const firstRate, leastRate, mostRate = 100 << 20, 8 << 20, 4 << 30

func (m *Manager) continuous(ctx context.Context, p *protection, j *Journal, x Machine) error {
	for _, d := range x.Disks { // what a crash of the daemon left
		s, err := m.host.MirrorState(x.UUID, d.Target)
		if err != nil {
			return err
		}
		if s.Other {
			return fmt.Errorf("disk %s is being copied or moved by something else", d.Target)
		}
		if s.Ours {
			if err := m.host.StopMirror(x.UUID, d.Target); err != nil {
				return err
			}
		}
	}
	run, err := j.Begin(true)
	if err != nil {
		return err
	}
	var names, started []string
	defer func() {
		// The connections first: from then on the guest waits for nothing of ours.
		run.Lost("protection was stopped")
		for _, n := range names {
			m.srv.Withdraw(n)
		}
		for _, d := range started {
			if err := m.host.StopMirror(x.UUID, d); err != nil {
				m.log.Debug("mirror not stopped", "machine", x.Name, "disk", d, "err", err)
			}
		}
	}()
	if err := run.Define(x.XML); err != nil {
		return err
	}
	if run.Fresh() {
		m.set(p, StateCopying, nil)
	} else {
		m.set(p, StateCompare, nil)
	}
	host, port, _ := net.SplitHostPort(m.srv.Addr().String())
	rate := int64(firstRate)
	for i, d := range x.Disks {
		n := m.srv.Offer(run.Export(i, func() { run.Lost("the machine closed the connection to its journal") }))
		names = append(names, n)
		if err := m.host.StartMirror(x.UUID, d.Target, Target{host, port, n}, rate); err != nil {
			return err
		}
		started = append(started, d.Target)
	}
	live, seen := false, time.Now()
	t := time.NewTicker(m.tickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-run.Ended():
			return run.Err()
		case <-t.C:
		}
		if live && time.Since(seen) < 30*m.tickEvery { // the connection tells sooner than asking
			continue
		}
		seen = time.Now()
		var done, total int64
		ready := 0
		for _, d := range x.Disks {
			s, err := m.host.MirrorState(x.UUID, d.Target)
			if err != nil {
				return err
			}
			if !s.Ours {
				return fmt.Errorf("the copy of disk %s has ended", d.Target)
			}
			if s.Ready {
				ready++
			}
			done, total = done+s.Done, total+s.Total
		}
		if live {
			if now, err := m.host.JournalMachine(x.UUID); err == nil && now.XML != x.XML && now.XML != "" {
				x.XML = now.XML
				if err := run.Define(now.XML); err != nil {
					return err
				}
			}
			m.expire(p)
			continue
		}
		if ready == len(x.Disks) {
			if err := run.Ready(time.Now()); err != nil {
				return err
			}
			live = true
			m.set(p, StateLive, nil)
			m.alert(p, nil)
			m.log.Info("continuous protection is up to date", "machine", x.Name)
			continue
		}
		if total > 0 {
			m.mu.Lock()
			p.copied = float64(done) / float64(total)
			m.mu.Unlock()
		}
		// The guest's own writes go through the same queue: keep it short.
		next := rate
		switch b := run.Backlog(); {
		case b > 0.3:
			next = max(leastRate, rate/2)
		case b < 0.05:
			next = min(mostRate, rate*2)
		}
		if next != rate {
			rate = next
			for _, d := range x.Disks {
				_ = m.host.MirrorRate(x.UUID, d.Target, rate)
			}
		}
	}
}

// interval takes one state, then waits for the next.
func (m *Manager) interval(ctx context.Context, p *protection, j *Journal, x Machine) error {
	if !x.Qcow2 {
		return errors.New("only machines whose disks are all qcow2 can record what changes; use the continuous mode")
	}
	m.mu.Lock()
	from := p.Checkpoint
	every := time.Duration(p.IntervalMinutes) * time.Minute
	m.mu.Unlock()
	if !j.Started() {
		from = ""
	}
	began := time.Now()
	if from == "" {
		m.set(p, StateCopying, nil)
	}
	next, err := m.host.Changes(ctx, x.UUID, from, func(c ChangeSet) error { return takeChanges(ctx, j, x, c) })
	if err != nil {
		return err
	}
	m.mu.Lock()
	p.Checkpoint = next
	err = m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.set(p, StateBetween, nil)
	m.alert(p, nil)
	m.expire(p)
	sleep(ctx, max(every-time.Since(began), m.tickEvery))
	return nil
}

// Started: the first copy is complete.
func (j *Journal) Started() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.meta.BaseReady
}

// expire deletes earlier generations whose newest state is older than what is kept.
func (m *Manager) expire(p *protection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keep := time.Duration(p.KeepHours) * time.Hour
	for len(p.gens) > 1 {
		g := p.gens[0]
		g.j.mu.Lock()
		old, busy := time.Since(time.Unix(0, g.j.ts)) > keep, len(g.j.views) > 0
		g.j.mu.Unlock()
		if !old || busy {
			return
		}
		_ = g.j.Close()
		if err := os.RemoveAll(g.dir); err != nil {
			m.log.Warn("old journal not deleted", "dir", g.dir, "err", err)
			return
		}
		p.gens = p.gens[1:]
	}
}

// Hold stops a machine's mirror while something else needs its disks: libvirt refuses backups,
// snapshots and live migration next to one. release lets it start again, with a comparison.
func (m *Manager) Hold(uuid string) (release func()) {
	m.mu.Lock()
	p := m.ps[strings.ToLower(uuid)]
	if p == nil || p.Mode == Interval || !p.Enabled {
		m.mu.Unlock()
		return func() {}
	}
	p.held++
	m.mu.Unlock()
	m.stop(p)
	m.mu.Lock()
	p.state = StateHeld
	m.mu.Unlock()
	return sync.OnceFunc(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if p.held--; m.ps[p.UUID] == p {
			m.startLocked(p)
		}
	})
}
