package flows

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/sdn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// World is what the manager needs from the rest of VirtoMir.
type World interface {
	// Machines are this host's and, with Host set, those of other members of the cluster.
	Machines(ctx context.Context) ([]Machine, error)
	HostAddresses() []netip.Addr
	Counters(ctx context.Context) ([]Counter, error)

	Firewall(uuid string) (virt.Firewall, error)
	SetFirewall(uuid string, fw virt.Firewall) (virt.FirewallResult, error)
	// Sets are the shared rule sets; SaveSet writes one into the list and into libvirt.
	Sets() []netacl.ACL
	SaveSet(a netacl.ACL) error
	DropSet(ctx context.Context, id string) error

	// Ports are a machine's adapters on software-defined networks. AddGroup makes a security
	// group with the port in it, DropGroup takes both back.
	Ports(uuid string) []sdn.Port
	AddGroup(ctx context.Context, g sdn.SecurityGroup, port string) error
	DropGroup(ctx context.Context, id, port string) error
}

// Counter is how much a machine sent and received since it started.
type Counter struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	In      uint64 `json:"in"`
	Out     uint64 `json:"out"`
}

// Settings of the page.
type Settings struct {
	// Sniff watches connections inside bridges with tcpdump.
	Sniff    bool `json:"sniff"`
	KeepDays int  `json:"keepDays"`
}

// was is a machine's firewall before the first segment took hold of it.
type was struct {
	Enabled   bool     `json:"enabled"`
	DefaultIn string   `json:"defaultIn"`
	Sets      []string `json:"sets"` // the segments' sets it follows
}

// undo is what puts the old state back.
type undo struct {
	Firewalls map[string]virt.Firewall `json:"firewalls,omitempty"`
	Tag       *Tag                     `json:"tag,omitempty"`
	Segment   *Segment                 `json:"segment,omitempty"`
	Group     string                   `json:"group,omitempty"`
	Port      string                   `json:"port,omitempty"`
}

// Trial is a change that undoes itself unless somebody keeps it. The timer runs in the
// daemon: these rules are about the machines' traffic, not about reaching this host, and a
// daemon that was away undoes an overdue change as soon as it is back.
type Trial struct {
	What    string    `json:"what"`
	Until   time.Time `json:"until"`
	Seconds int       `json:"seconds"`
	// Error is why undoing did not work yet; it is tried again.
	Error string `json:"error,omitempty"`
	Undo  *undo  `json:"undo,omitempty"`
}

// TrialSeconds is how long a change waits to be kept.
const TrialSeconds = 120

type state struct {
	Settings Settings         `json:"settings"`
	Tags     []Tag            `json:"tags"`
	Segments []Segment        `json:"segments"`
	Before   map[string]was   `json:"before,omitempty"`
	Known    map[string][]NIC `json:"known,omitempty"` // addresses of machines that are off
	Trial    *Trial           `json:"trial,omitempty"`
}

// Manager watches the traffic and keeps the segments in force.
type Manager struct {
	World   World
	Runner  Runner
	Table   Table
	Sniffer *Sniffer
	Store   *Store
	Log     *slog.Logger
	// Mark tells this host's rule sets from those of other members.
	Mark string

	path string
	now  func() time.Time

	work sync.Mutex // one change at a time
	mu   sync.RWMutex
	st   state

	life     context.Context // of Run; the sniffer lives as long
	folder   Folder
	source   string
	missing  []Missing
	machines []Machine
	counters []Counter
	problems map[string]string // by tag
	waiting  map[string][]string
}

// Open loads the state kept in dir ("" keeps nothing).
func Open(dir string, w World, r Runner, log *slog.Logger) (*Manager, error) {
	m := &Manager{World: w, Runner: r, Sniffer: &Sniffer{}, Log: log, Mark: "0000", now: time.Now, problems: map[string]string{}, waiting: map[string][]string{}}
	if m.Log == nil {
		m.Log = slog.New(slog.DiscardHandler)
	}
	m.st.Settings.KeepDays = DefaultKeepDays
	var err error
	if m.Store, err = OpenStore(dir); dir == "" {
		return m, err
	}
	m.path = filepath.Join(dir, "traffic.json")
	b, err2 := os.ReadFile(m.path)
	switch {
	case errors.Is(err2, fs.ErrNotExist):
	case err2 != nil:
		return m, errors.Join(err, err2)
	default:
		var st state
		if e := json.Unmarshal(b, &st); e != nil {
			return m, errors.Join(err, atomicfile.Quarantine(m.path, e))
		}
		m.st = st
	}
	return m, err
}

// change alters a copy of the state and keeps it only when it is saved.
func (m *Manager) change(fn func(st *state) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.st.clone()
	if err := fn(&st); err != nil {
		return err
	}
	if m.path != "" {
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return err
		}
		if err := write(m.path, b); err != nil {
			return err
		}
	}
	m.st = st
	return nil
}

func (s state) clone() state {
	s.Tags, s.Segments = slices.Clone(s.Tags), slices.Clone(s.Segments)
	s.Before, s.Known = maps.Clone(s.Before), maps.Clone(s.Known)
	if s.Before == nil {
		s.Before = map[string]was{}
	}
	if s.Known == nil {
		s.Known = map[string][]NIC{}
	}
	return s
}

func (m *Manager) state() state {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.st.clone()
}

// look asks for the machines; one that is off keeps the addresses it had, unless another
// machine has them now, so a restart does not change the rules of a segment twice.
func (m *Manager) look(ctx context.Context) ([]Machine, error) {
	ms, err := m.World.Machines(ctx)
	if err != nil {
		return nil, err
	}
	st := m.state()
	taken := map[netip.Addr]bool{}
	for _, x := range ms {
		for _, a := range x.Addresses() {
			taken[a] = true
		}
	}
	known, changed := map[string][]NIC{}, false
	for i, x := range ms {
		if x.Host != "" {
			continue
		}
		old := st.Known[x.ID]
		if len(x.Addresses()) > 0 {
			known[x.ID] = x.NICs
			changed = changed || !sameNICs(old, x.NICs)
			continue
		}
		var keep []NIC
		for _, n := range old {
			n.Addresses = slices.DeleteFunc(slices.Clone(n.Addresses), func(a netip.Addr) bool { return taken[a.Unmap().WithZone("")] })
			if len(n.Addresses) > 0 {
				keep = append(keep, n)
			}
		}
		if len(keep) > 0 {
			ms[i].NICs, known[x.ID] = keep, keep
		}
		changed = changed || !sameNICs(old, keep)
	}
	if changed || len(known) != len(st.Known) {
		if err := m.change(func(st *state) error { st.Known = known; return nil }); err != nil {
			m.Log.Warn("traffic: addresses", "err", err)
		}
	}
	m.mu.Lock()
	m.machines = ms
	m.mu.Unlock()
	return ms, nil
}

func sameNICs(a, b []NIC) bool {
	return slices.EqualFunc(a, b, func(x, y NIC) bool {
		return x.Network == y.Network && x.Bridge == y.Bridge && x.MAC == y.MAC && slices.Equal(x.Addresses, y.Addresses)
	})
}

// Sample looks at the connections once.
func (m *Manager) Sample(ctx context.Context) error {
	ms, err := m.look(ctx)
	if err != nil {
		return err // libvirt is away: whose traffic it is cannot be told
	}
	cs, source, tableErr := m.Table.Conns(ctx)
	missing := m.Table.Missing(tableErr)
	sniffed, sniffing, sniffErr := m.Sniffer.Drain()
	switch {
	case sniffing && sniffErr != "":
		missing = append(missing, Missing{"sniff", "Connections inside a bridge are not seen: tcpdump does not run.", sniffErr})
	case sniffing:
		cs = append(cs, sniffed...)
		missing = slices.DeleteFunc(missing, func(x Missing) bool { return x.ID == "bridge" })
	}
	var counters []Counter
	if tableErr != nil {
		counters, _ = m.World.Counters(ctx)
	}
	book := NewBook(ms, m.World.HostAddresses())
	m.Store.Add(m.folder.Fold(m.now(), cs, book), book.names)
	m.mu.Lock()
	m.source, m.missing, m.counters = source, missing, counters
	m.mu.Unlock()
	return nil
}

// Run looks, keeps the segments in force and ends trials until ctx is done. The rules stay
// when VirtoMir stops.
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.life = ctx
	m.mu.Unlock()
	m.Sniffer.Set(ctx, m.state().Settings.Sniff)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := map[string]string{}
	say := func(what string, err error) {
		s := ""
		if err != nil {
			s = err.Error()
		}
		if s != "" && last[what] != s {
			m.Log.Warn("traffic: "+what, "err", s)
		}
		last[what] = s
	}
	var sample, keep, save time.Time
	for {
		now := m.now()
		m.endOverdue(ctx, now)
		if now.Sub(sample) >= 20*time.Second {
			sample = now
			say("connections", m.Sample(ctx))
		}
		if now.Sub(keep) >= time.Minute {
			keep = now
			m.work.Lock()
			say("segments", m.reconcile(ctx))
			m.work.Unlock()
		}
		if now.Sub(save) >= 5*time.Minute {
			save = now
			say("history", m.Store.Save(now, m.state().Settings.KeepDays))
		}
		select {
		case <-ctx.Done():
			say("history", m.Store.Save(m.now(), m.state().Settings.KeepDays))
			return
		case <-tick.C:
		}
	}
}

// Overview is the state of the page.
type Overview struct {
	Source   string    `json:"source"` // netlink, proc or "" (counters only)
	Missing  []Missing `json:"missing"`
	Since    time.Time `json:"since,omitzero"`
	Settings Settings  `json:"settings"`
	Trial    *Trial    `json:"trial,omitempty"`
	Tags     []TagView `json:"tags"`
	Segments []View    `json:"segments"`
	Machines []Machine `json:"machines"`
	Counters []Counter `json:"counters"`
}

// TagView is a tag with the machines that have it now.
type TagView struct {
	Tag
	Members []string `json:"members"`
}

// View is a segment with what it would block or what is wrong with it.
type View struct {
	Segment
	// Blocks is how many of the seen kinds of traffic it would not let through.
	Blocks  int      `json:"blocks"`
	Problem string   `json:"problem,omitempty"`
	Waiting []string `json:"waiting,omitempty"` // machines without a known address
}

// watchDays is how far back a segment is held against what was seen.
const watchDays = 14

// Overview puts the page together.
func (m *Manager) Overview() Overview {
	st := m.state()
	o := Overview{Since: m.Store.Since(), Settings: st.Settings, Tags: []TagView{}, Segments: []View{}}
	m.mu.RLock()
	o.Source = m.source
	o.Missing, o.Machines, o.Counters = append([]Missing{}, m.missing...), append([]Machine{}, m.machines...), append([]Counter{}, m.counters...)
	problems, waiting := maps.Clone(m.problems), maps.Clone(m.waiting)
	m.mu.RUnlock()
	if t := st.Trial; t != nil {
		o.Trial = &Trial{What: t.What, Until: t.Until, Error: t.Error, Seconds: max(0, int(t.Until.Sub(m.now()).Seconds()))}
	}
	for _, t := range st.Tags {
		v := TagView{Tag: t, Members: []string{}}
		for _, x := range withTag(t, o.Machines) {
			v.Members = append(v.Members, x.ID)
		}
		o.Tags = append(o.Tags, v)
	}
	for _, s := range st.Segments {
		v := View{Segment: s, Problem: problems[s.Tag], Waiting: waiting[s.Tag]}
		if bs, err := m.wouldBlock(s, st.Tags); err != nil {
			v.Problem = cmp.Or(v.Problem, err.Error())
		} else {
			v.Blocks = len(bs)
		}
		o.Segments = append(o.Segments, v)
	}
	return o
}

// Flows are the flows of the last days with the names of their machines.
func (m *Manager) Flows(days int) ([]Flow, map[string]string) {
	fs, names := m.Store.Between(m.now().Add(-time.Duration(days) * 24 * time.Hour))
	for _, x := range m.known() {
		names[x.ID] = x.Name
	}
	return fs, names
}

func (m *Manager) known() []Machine {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return slices.Clone(m.machines)
}

func (m *Manager) sets() map[string][]virt.FirewallRule {
	out := map[string][]virt.FirewallRule{}
	for _, a := range m.World.Sets() {
		out[a.ID] = a.Rules
	}
	return out
}

func (m *Manager) firewalls(ms []Machine) map[string]virt.Firewall {
	out := map[string]virt.Firewall{}
	for _, x := range ms {
		if x.Host == "" {
			if fw, err := m.World.Firewall(x.ID); err == nil {
				out[x.ID] = fw
			}
		}
	}
	return out
}

func tagOf(tags []Tag, id string) (Tag, bool) {
	i := slices.IndexFunc(tags, func(t Tag) bool { return t.ID == id })
	if i < 0 {
		return Tag{}, false
	}
	return tags[i], true
}

func segmentOf(ss []Segment, tag string) (Segment, bool) {
	i := slices.IndexFunc(ss, func(s Segment) bool { return s.Tag == tag })
	if i < 0 {
		return Segment{}, false
	}
	return ss[i], true
}

// Blocked is what a saved segment would have blocked in the last days.
func (m *Manager) Blocked(tag string) ([]Blocked, error) {
	st := m.state()
	s, ok := segmentOf(st.Segments, tag)
	if !ok {
		return nil, fmt.Errorf("%w: no segment for tag %s", ErrNotFound, tag)
	}
	return m.wouldBlock(s, st.Tags)
}

func (m *Manager) wouldBlock(s Segment, tags []Tag) ([]Blocked, error) {
	ms := m.known()
	t, _ := tagOf(tags, s.Tag)
	fs, _ := m.Flows(watchDays)
	return WouldBlock(s, tags, ms, m.firewalls(withTag(t, ms)), m.sets(), fs, m.Mark)
}

// Propose writes a proposal for one machine from the last days.
func (m *Manager) Propose(uuid string, days int) (Proposal, error) {
	ms := m.known()
	i := slices.IndexFunc(ms, func(x Machine) bool { return x.ID == uuid && x.Host == "" })
	if i < 0 {
		return Proposal{}, fmt.Errorf("%w: no machine %s on this host", ErrNotFound, uuid)
	}
	fw, err := m.World.Firewall(uuid)
	if err != nil {
		return Proposal{}, err
	}
	fs, _ := m.Flows(days)
	p := Propose(ms[i], ms, fs, fw, m.sets(), m.World.HostAddresses(), m.now())
	p.Ports = m.World.Ports(uuid)
	if len(fw.Adapters) == 0 && len(p.Ports) == 0 {
		p.warn("This machine has no adapter a firewall can apply to.")
	}
	return p, nil
}

// Draft is a proposed segment.
type Draft struct {
	Segment  Segment       `json:"segment"`
	Skipped  []SkippedFlow `json:"skipped"`
	Warnings []string      `json:"warnings"`
}

// ProposeSegment writes a segment for a tag from the last days; it is not saved.
func (m *Manager) ProposeSegment(tag string, days int) (Draft, error) {
	st := m.state()
	t, ok := tagOf(st.Tags, tag)
	if !ok {
		return Draft{}, fmt.Errorf("%w: no tag %s", ErrNotFound, tag)
	}
	ms := m.known()
	fs, _ := m.Flows(days)
	s, skipped, warnings := ProposeSegment(t, st.Tags, ms, fs, m.firewalls(withTag(t, ms)), m.sets(), m.World.HostAddresses(), m.now())
	return Draft{Segment: s, Skipped: append([]SkippedFlow{}, skipped...), Warnings: append([]string{}, warnings...)}, nil
}

// SetSettings saves the settings.
func (m *Manager) SetSettings(s Settings) error {
	if s.KeepDays == 0 {
		s.KeepDays = DefaultKeepDays
	}
	if s.KeepDays < 1 || s.KeepDays > 90 {
		return invalidf("traffic is kept for 1 to 90 days")
	}
	if err := m.change(func(st *state) error { st.Settings = s; return nil }); err != nil {
		return err
	}
	m.mu.RLock()
	life := m.life
	m.mu.RUnlock()
	if life != nil {
		m.Sniffer.Set(life, s.Sniff)
	}
	return nil
}

// Seen is what was last seen of the connection a question is about.
func (m *Manager) Seen(q Question) *Flow {
	party := func(s string) string {
		for _, x := range m.known() {
			if x.ID == s {
				return MachineParty(s)
			}
			if a, err := netip.ParseAddr(s); err == nil && slices.Contains(x.Addresses(), a) {
				return MachineParty(x.ID)
			}
		}
		if a, err := netip.ParseAddr(s); err == nil {
			return AddressParty(a)
		}
		return s // host, outside
	}
	from, to := party(q.From), party(q.To)
	fs, _ := m.Flows(watchDays)
	var best *Flow
	for _, f := range fs {
		anyone := from == partyOutside && (f.From == partyOutside || f.From[:min(2, len(f.From))] == kindAddress)
		if (f.From == from || anyone) && f.To == to && f.Protocol == q.Protocol && f.Port == q.Port && (best == nil || f.Last.After(best.Last)) {
			best = &f
		}
	}
	return best
}
