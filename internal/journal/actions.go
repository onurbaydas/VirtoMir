package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// Info is a protection as the UI shows it.
type Info struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
	Settings
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	// Retry is when it tries again after an error.
	Retry time.Time `json:"retry,omitzero"`
	// Copied is the share of the first copy or comparison that is done, 0 to 1.
	Copied float64 `json:"copied"`
	// SameStorage: the journal is on the storage of the disks and is lost with it.
	SameStorage bool `json:"sameStorage"`
	// From: taken over from that host.
	From string `json:"from,omitempty"`
	// Copy is how the copy on another host does.
	Copy     *CopyInfo `json:"copy,omitempty"`
	Undo     *Undo     `json:"undo,omitempty"`
	Timeline Status    `json:"timeline"`
}

func (m *Manager) get(uuid string) (*protection, error) {
	p := m.ps[strings.ToLower(uuid)]
	if p == nil {
		return nil, &said{ErrNotFound, "This machine is not protected."}
	}
	return p, nil
}

func (m *Manager) info(p *protection) Info {
	i := Info{UUID: p.UUID, Name: p.Name, Settings: p.Settings, State: p.state, Error: p.err, Retry: p.retry, Copied: p.copied, SameStorage: p.same, From: p.From, Undo: p.Undo,
		Timeline: Status{Disks: []Disk{}, Spans: []Span{}, Bookmarks: []Bookmark{}, Activity: []Activity{}, Phase: "idle"}}
	if p.CopyTo != "" {
		c := p.copy
		i.Copy = &c
	}
	for _, g := range p.gens {
		s := g.j.Status()
		t := &i.Timeline
		t.Disks, t.Phase, t.QueuedBytes, t.LagMs = s.Disks, s.Phase, s.QueuedBytes, s.LagMs
		t.Spans, t.Bookmarks, t.Activity = append(t.Spans, s.Spans...), append(t.Bookmarks, s.Bookmarks...), append(t.Activity, s.Activity...)
		if !s.Memory.IsZero() {
			t.Memory, t.MemoryBytes = s.Memory, s.MemoryBytes
		}
		t.LogBytes, t.BaseBytes = t.LogBytes+s.LogBytes, t.BaseBytes+s.BaseBytes
	}
	return i
}

// Get describes one protection.
func (m *Manager) Get(uuid string) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.get(uuid)
	if err != nil {
		return Info{}, err
	}
	return m.info(p), nil
}

// List describes them all, by name.
func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Info{}
	for _, p := range m.ps {
		out = append(out, m.info(p))
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (s Settings) check() error {
	switch {
	case s.Mode != Continuous && s.Mode != Interval && s.Mode != Ready:
		return invalidf("The mode is continuous, interval or ready.")
	case s.Mode == Ready && (s.IntervalSeconds < 10 || s.IntervalSeconds > 3600):
		return invalidf("Save the memory every 10 seconds to 1 hour.")
	case s.KeepHours < 1 || s.KeepHours > 24*30:
		return invalidf("Keep between 1 hour and 30 days.")
	case s.MaxGiB < 1 || s.MaxGiB > 64<<10:
		return invalidf("The journal's size limit is between 1 GiB and 64 TiB.")
	case s.Mode == Interval && (s.IntervalMinutes < 1 || s.IntervalMinutes > 24*60):
		return invalidf("The interval is between 1 minute and 1 day.")
	case s.CopyTo != "" && s.CopyPool == "":
		return invalidf("Pick the pool on the other host that keeps the copy.")
	}
	return nil
}

const folder = ".virtomir-journal"

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// Put protects a machine, or changes how.
func (m *Manager) Put(uuid string, s Settings) (Info, error) {
	uuid = strings.ToLower(uuid)
	if s.CopyTo == "" {
		s.CopyPool = ""
	}
	if err := s.check(); err != nil {
		return Info{}, err
	}
	if !uuidRE.MatchString(uuid) {
		return Info{}, invalidf("That is no machine.")
	}
	m.mu.Lock()
	p := m.ps[uuid]
	m.mu.Unlock()
	if p != nil && p.From != "" && s.Enabled {
		if _, err := m.host.JournalMachine(uuid); err != nil {
			return Info{}, refusedf("This journal came from %s. Make a machine from it first.", p.From)
		}
	}
	if p == nil || s.Enabled {
		x, err := m.host.JournalMachine(uuid)
		if err != nil {
			return Info{}, err
		}
		if x.Why != "" {
			return Info{}, refusedf("%s", x.Why)
		}
		if s.Mode == Interval && !x.Qcow2 {
			return Info{}, refusedf("Only machines whose disks are all qcow2 can record what changes. Use the continuous mode.")
		}
		if s.Mode == Ready && x.NoMemory != "" {
			return Info{}, refusedf("%s", x.NoMemory)
		}
		if p == nil {
			pools, err := m.host.PoolFolders()
			if err != nil {
				return Info{}, err
			}
			root := pools[s.Pool]
			if root == "" {
				return Info{}, invalidf("Pick a started directory or NFS pool for the journal.")
			}
			p = &protection{UUID: uuid, Name: x.Name, Dir: filepath.Join(root, folder, uuid)}
			if o, err := readOwner(p.Dir); err == nil && o.ID != m.id {
				return Info{}, refusedf("Pool %s has a journal of this machine that %s keeps. Take it over or delete it first.", s.Pool, o.Host)
			}
			if err := os.MkdirAll(p.Dir, 0o700); err != nil {
				return Info{}, err
			}
		}
	}
	if p.Pool != "" && s.Pool != p.Pool {
		return Info{}, refusedf("The journal is in pool %s. To move it, stop protecting the machine and delete the journal, then start again in the other pool.", p.Pool)
	}
	m.stop(p)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.Mode != s.Mode {
		p.Checkpoint = ""
	}
	moved := p.CopyTo != s.CopyTo || p.CopyPool != s.CopyPool
	p.Settings = s
	if m.ps[uuid] == nil {
		m.ps[uuid] = p
		if m.ctx != nil {
			m.openAll(p) // one that was kept when protection ended
		}
	}
	for _, g := range p.gens {
		o := m.options(p)
		g.j.SetLimits(o.Keep, o.MaxBytes, o.MinFree)
	}
	if err := m.save(); err != nil {
		return Info{}, err
	}
	m.beatOne(p)
	p.err = ""
	m.startLocked(p)
	if moved || p.stopCopy == nil {
		m.startCopy(p)
	}
	return m.info(p), nil
}

// Remove stops protecting a machine. data deletes its journal too; otherwise it stays in the
// pool and is found again when the machine is protected there.
func (m *Manager) Remove(uuid string, data bool) error {
	m.mu.Lock()
	p, err := m.get(uuid)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.stop(p)
	m.endCopy(p)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range p.gens {
		g.j.mu.Lock()
		busy := len(g.j.views) > 0
		g.j.mu.Unlock()
		if busy {
			m.startLocked(p)
			m.startCopy(p)
			return refusedf("A machine is being made from this journal. Try again when that has finished.")
		}
	}
	delete(m.ps, p.UUID)
	if err := m.save(); err != nil {
		m.ps[p.UUID] = p
		return err
	}
	for _, g := range p.gens {
		_ = g.j.Close()
	}
	p.gens = nil
	m.alert(p, nil)
	if data {
		return os.RemoveAll(p.Dir)
	}
	return nil
}

// find is the newest whole state at or before t, over all generations.
func (m *Manager) find(uuid string, t time.Time) (*protection, *Journal, Moment, error) {
	m.mu.Lock()
	p, err := m.get(uuid)
	var gens []*generation
	if err == nil {
		gens = slices.Clone(p.gens)
	}
	m.mu.Unlock()
	if err != nil {
		return nil, nil, Moment{}, err
	}
	if t.IsZero() {
		t = time.Now()
	}
	for _, g := range slices.Backward(gens) {
		x, err := g.j.At(t)
		if err == nil {
			return p, g.j, x, nil
		}
		if !errors.Is(err, ErrNoMoment) {
			return nil, nil, Moment{}, err
		}
	}
	return nil, nil, Moment{}, refusedf("The journal does not go back that far.")
}

// Moment says which state one gets for a time.
func (m *Manager) Moment(uuid string, t time.Time) (time.Time, error) {
	_, _, x, err := m.find(uuid, t)
	return x.At, err
}

// Bookmark names the present moment, or an earlier one.
func (m *Manager) Bookmark(uuid, name string, at time.Time) (Bookmark, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return Bookmark{}, invalidf("Give the bookmark a name of at most 100 characters.")
	}
	if at.IsZero() {
		m.mu.Lock()
		p, err := m.get(uuid)
		var j *Journal
		if err == nil && len(p.gens) > 0 {
			j = p.gens[len(p.gens)-1].j
		}
		m.mu.Unlock()
		if err != nil {
			return Bookmark{}, err
		}
		if j != nil {
			b, err := j.Bookmark(name)
			if err == nil || !errors.Is(err, ErrNoMoment) {
				return b, err
			}
		}
		return Bookmark{}, refusedf("The journal is not up to date now, so the present moment cannot be marked.")
	}
	_, j, _, err := m.find(uuid, at)
	if err != nil {
		return Bookmark{}, err
	}
	return j.BookmarkAt(name, at)
}

// DropBookmark forgets a bookmark.
func (m *Manager) DropBookmark(uuid, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.get(uuid)
	if err != nil {
		return err
	}
	for _, g := range p.gens {
		if ok, err := g.j.DropBookmark(id); ok || err != nil {
			return err
		}
	}
	return &said{ErrNotFound, "There is no such bookmark."}
}

// MakeMachine makes a new machine of the state at t (zero: the newest). It is not started.
func (m *Manager) MakeMachine(ctx context.Context, uuid string, t time.Time, n NewMachine, report func(string)) (string, []string, error) {
	_, j, x, err := m.find(uuid, t)
	if err != nil {
		return "", nil, err
	}
	xml, err := j.Definition(x.Seq)
	if err != nil {
		return "", nil, err
	}
	v, err := j.View(x.Seq)
	if err != nil {
		return "", nil, err
	}
	defer v.Close()
	return m.host.MakeMachine(ctx, xml, v.Disks(), n, func(i int, w DiskWriter) error {
		var done int64
		shown := time.Time{}
		return v.Walk(ctx, i, func(off int64, p []byte) error {
			if done += int64(len(p)); time.Since(shown) > time.Second {
				shown = time.Now()
				report(fmt.Sprintf("Writing disk %d of %d: %.1f GiB", i+1, len(v.Disks()), float64(done)/(1<<30)))
			}
			return w(off, p)
		})
	})
}

// GoBack puts a machine that is off back to the state at t. Its present images are not touched:
// it gets new ones, and Undo has the way back.
func (m *Manager) GoBack(ctx context.Context, uuid string, t time.Time, report func(string)) (time.Time, error) {
	p, j, x, err := m.find(uuid, t)
	if err != nil {
		return time.Time{}, err
	}
	now, err := m.host.JournalMachine(p.UUID)
	if err != nil {
		return time.Time{}, err
	}
	if now.Running {
		return time.Time{}, refusedf("Shut %s down first.", now.Name)
	}
	v, err := j.View(x.Seq)
	if err != nil {
		return time.Time{}, err
	}
	defer v.Close()
	old, err := m.host.SwapDisks(ctx, p.UUID, v.Disks(), func(i int, path string) error {
		shown := time.Time{}
		return v.WriteFile(ctx, i, path, "qcow2", func(done int64) {
			if time.Since(shown) > time.Second {
				shown = time.Now()
				report(fmt.Sprintf("Writing disk %d of %d: %.1f GiB", i+1, len(v.Disks()), float64(done)/(1<<30)))
			}
		})
	})
	if err != nil {
		return time.Time{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p.Undo = &Undo{At: time.Now().UTC(), Moment: x.At, Images: old}
	p.Checkpoint = ""
	return x.At, m.save()
}

// UndoGoBack makes the machine use the images it had before GoBack. Those it has now stay as
// files, and undoing again switches back to them.
func (m *Manager) UndoGoBack(uuid string) error {
	m.mu.Lock()
	p, err := m.get(uuid)
	var u *Undo
	if err == nil {
		u = p.Undo
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if u == nil {
		return refusedf("There is nothing to undo.")
	}
	old, err := m.host.PointDisks(p.UUID, u.Images)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p.Undo = &Undo{At: time.Now().UTC(), Moment: u.At, Images: old}
	p.Checkpoint = ""
	return m.save()
}

// ---- Journals on storage several hosts see --------------------------------------------------

// owner says which host writes a machine's journal. Beat changes every few seconds while that
// host lives.
type owner struct {
	ID       string   `json:"id"` // of the installation: two hosts may have one name
	Host     string   `json:"host"`
	UUID     string   `json:"uuid"`
	Name     string   `json:"name"`
	Beat     int64    `json:"beat"`
	Settings Settings `json:"settings"`
}

func readOwner(dir string) (owner, error) {
	var o owner
	b, err := os.ReadFile(filepath.Join(dir, "owner.json"))
	if err != nil {
		return o, err
	}
	return o, json.Unmarshal(b, &o)
}

func (m *Manager) beat() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.ps {
		m.beatOne(p)
	}
}

func (m *Manager) owner(p *protection) owner {
	return owner{ID: m.id, Host: m.self, UUID: p.UUID, Name: p.Name, Beat: time.Now().UnixNano(), Settings: p.Settings}
}

// beatOne shows that this host still has the journal, or learns that it has not. Under mu.
func (m *Manager) beatOne(p *protection) bool {
	o, err := readOwner(p.Dir)
	if err == nil && o.ID != m.id {
		if p.Enabled {
			p.Enabled = false
			p.err = fmt.Sprintf("%s has taken over this journal.", o.Host)
			p.state = StateDisabled
			if p.cancel != nil {
				p.cancel()
			}
			if p.stopCopy != nil {
				p.stopCopy()
			}
			_ = m.save()
			m.log.Error("journal taken over by another host", "machine", p.Name, "host", o.Host)
		}
		return false
	}
	b, _ := json.Marshal(m.owner(p))
	if err := atomicfile.Write(filepath.Join(p.Dir, "owner.json"), b, 0o600); err != nil {
		m.log.Debug("journal owner not written", "machine", p.Name, "err", err)
	}
	return true
}

// Foreign is a journal in one of this host's pools that another host wrote.
type Foreign struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
	Host string `json:"host"`
	Pool string `json:"pool"`
	// Copy: that host sends it here; otherwise both hosts see the storage.
	Copy bool `json:"copy,omitempty"`
	// Complete: a copy that machines can be made from.
	Complete bool `json:"complete,omitempty"`
	// Seen is when that host last wrote it, by this host's clock for a copy.
	Seen time.Time `json:"seen,omitzero"`
}

// Foreign lists the journals of other hosts.
func (m *Manager) Foreign() ([]Foreign, error) {
	pools, err := m.host.PoolFolders()
	if err != nil {
		return nil, err
	}
	out := []Foreign{}
	for pool, root := range pools {
		entries, _ := os.ReadDir(filepath.Join(root, folder))
		for _, e := range entries {
			if !uuidRE.MatchString(e.Name()) {
				continue
			}
			if o, err := readOwner(filepath.Join(root, folder, e.Name())); err == nil && o.ID != m.id && o.UUID == e.Name() {
				x := Foreign{UUID: o.UUID, Name: o.Name, Host: o.Host, Pool: pool, Seen: time.Unix(0, o.Beat).UTC()}
				for _, d := range copiesIn(filepath.Join(root, folder, e.Name())) {
					y, err := readMeta(d)
					x.Copy, x.Complete = true, x.Complete || err == nil && y.BaseReady
				}
				out = append(out, x)
			}
		}
	}
	slices.SortFunc(out, func(a, b Foreign) int { return strings.Compare(a.Name+a.Pool, b.Name+b.Pool) })
	return out, nil
}

// TakeOver makes the journal of a host that failed this host's, so machines can be made from it.
// A host that still writes it is noticed and keeps it.
func (m *Manager) TakeOver(ctx context.Context, pool, uuid string) error {
	uuid = strings.ToLower(uuid)
	pools, err := m.host.PoolFolders()
	if err != nil {
		return err
	}
	if pools[pool] == "" || !uuidRE.MatchString(uuid) {
		return &said{ErrNotFound, "There is no such journal."}
	}
	dir := filepath.Join(pools[pool], folder, uuid)
	was, err := readOwner(dir)
	if err != nil || was.UUID != uuid {
		return &said{ErrNotFound, "There is no such journal."}
	}
	m.mu.Lock()
	_, here := m.ps[uuid]
	running := m.ctx != nil
	m.mu.Unlock()
	if here || was.ID == m.id {
		return refusedf("This host keeps a journal of that machine already.")
	}
	if !running {
		return refusedf("The journals are not ready yet. Try again in a moment.")
	}
	// Several beats, without trusting the two clocks to agree.
	if !sleep(ctx, 4*m.beatEvery) {
		return ctx.Err()
	}
	now, err := readOwner(dir)
	if err != nil {
		return err
	}
	if now.Beat != was.Beat {
		return refusedf("%s still writes this journal. Shut that host down first, or protect the machine from there.", now.Host)
	}
	if c := copiesIn(dir); len(c) > 0 && !slices.ContainsFunc(c, func(d string) bool { x, err := readMeta(d); return err == nil && x.BaseReady }) {
		return refusedf("The first copy from %s was never finished, so there is nothing to make a machine of.", was.Host)
	}
	p := &protection{UUID: uuid, Name: was.Name, Settings: was.Settings, Dir: dir, From: was.Host, state: StateDisabled}
	p.Enabled, p.Pool, p.CopyTo, p.CopyPool = false, pool, "", ""
	if p.check() != nil {
		p.Settings = Settings{Mode: Continuous, Pool: pool, KeepHours: 24, MaxGiB: 50}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(owner{ID: m.id, Host: m.self, UUID: uuid, Name: p.Name, Beat: time.Now().UnixNano(), Settings: p.Settings})
	if err := atomicfile.Write(filepath.Join(dir, "owner.json"), b, 0o600); err != nil {
		return err
	}
	m.ps[uuid] = p // from here on a copy's sender is refused
	m.mu.Unlock()
	m.release(uuid)
	err = own(dir)
	m.mu.Lock()
	if err != nil {
		delete(m.ps, uuid)
		return err
	}
	m.openAll(p)
	for _, g := range p.gens { // what the other host may still have on its way ends up behind the seal
		if err := g.j.ask(&item{kind: itSeal}); err != nil {
			return err
		}
	}
	m.log.Warn("journal taken over", "machine", p.Name, "from", was.Host)
	return m.save()
}
