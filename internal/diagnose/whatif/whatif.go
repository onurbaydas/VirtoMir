// Package whatif answers "what if this server, this storage pool or this network went away?":
// which machines stop, where the others would run, how much memory is left, whether another
// failure would still be survived, and which published ports, backups and replications go. It
// plans with the same placement rules high availability uses and changes nothing.
package whatif

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"

	d "github.com/onurbaydas/virtomir/internal/diagnose"
	"github.com/onurbaydas/virtomir/internal/ha"
	"github.com/onurbaydas/virtomir/internal/placement"
)

// ErrNotFound: there is no such host, pool or network.
var ErrNotFound = errors.New("there is no such host, storage pool or network")

// World is the installation as it is now.
type World struct {
	Hosts []d.Inventory
	// Silent are members that did not answer: nothing is known about them.
	Silent []string
	Rules  []placement.Rule
	HA     HA
}

// HA is what high availability would do.
type HA struct {
	On bool // it restarts machines by itself
	// Policies are the protected machines, the most important first.
	Policies []ha.VMPolicy
	Witness  bool // one more vote, reachable now
	Members  int  // of the cluster, the silent ones included
	// Fenced are the members (by ID) that can be proven off without a person.
	Fenced map[string]bool
}

// Target is what goes away.
type Target struct {
	Kind string `json:"kind"` // host, pool or network
	Host string `json:"host"` // member ID ("" on a host that is alone)
	Name string `json:"name"` // of the pool or network
	// Planned: a host is switched off on purpose, so its machines can be moved first.
	Planned bool `json:"planned"`
}

// Result is the answer.
type Result struct {
	Summary d.Msg `json:"summary"`
	// Stops are running machines that stop and stay off; Moves go on running on another host
	// (moved before, or started again there); Cut lose a network but keep running.
	Stops []Fate `json:"stops"`
	Moves []Fate `json:"moves"`
	Cut   []Fate `json:"cut"`
	// Off are machines that are switched off already and cannot be started meanwhile.
	Off      []string `json:"off"`
	Hosts    []After  `json:"hosts"`
	Quorum   *Quorum  `json:"quorum,omitempty"`
	Next     *Death   `json:"next,omitempty"` // the worst further failure of a host
	Services []d.Msg  `json:"services"`       // published to users, gone meanwhile
	Backups  []d.Msg  `json:"backups"`        // backups and replications that stop or lose their target
	Advice   []d.Msg  `json:"advice"`
	Silent   []string `json:"silent"`
}

// Fate is what becomes of one machine.
type Fate struct {
	UUID   string     `json:"uuid"`
	Name   string     `json:"name"`
	Host   string     `json:"host"`
	To     string     `json:"to,omitempty"`
	MemMiB uint64     `json:"memMiB"`
	Why    d.Msg      `json:"why"`
	Backup *time.Time `json:"backup,omitempty"` // its newest backup that is still there
}

// After is a surviving host.
type After struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	MemMiB  uint64 `json:"memMiB"`
	FreeNow uint64 `json:"freeNowMiB"`
	Free    uint64 `json:"freeMiB"`
	Arrive  int    `json:"arrive"`
}

// Quorum is the vote of the members that are left.
type Quorum struct {
	Votes int  `json:"votes"`
	Total int  `json:"total"`
	Need  int  `json:"need"`
	Kept  bool `json:"kept"`
}

// Death is what the failure of one host would mean.
type Death struct {
	HostID string `json:"hostId"`
	Host   string `json:"host"`
	// Fits: the others have the memory for all of its running machines; ShortMiB is missing.
	Fits     bool     `json:"fits"`
	ShortMiB uint64   `json:"shortMiB"`
	NoRoom   []string `json:"noRoom"`
	Machines int      `json:"machines"`
	MemMiB   uint64   `json:"memMiB"`
	// Stay are machines that would not come back by themselves, with why.
	Stay []Fate `json:"stay"`
}

// Capacity is the answer to "is it enough when one host dies?".
type Capacity struct {
	Enough  bool     `json:"enough"`
	Summary d.Msg    `json:"summary"`
	Hosts   []Death  `json:"hosts"` // the worst first
	Silent  []string `json:"silent"`
}

type state struct {
	w     World
	free  map[string]uint64 // MiB by host
	runs  map[string]string // machine → host
	hosts []d.Inventory     // the ones that are left
}

func free(i d.Inventory) uint64 {
	if i.MemUsedMiB >= i.MemMiB {
		return 0
	}
	return i.MemMiB - i.MemUsedMiB
}

func (w World) without(host string) *state {
	s := &state{w: w, free: map[string]uint64{}, runs: map[string]string{}}
	for _, h := range w.Hosts {
		if h.HostID == host {
			continue
		}
		s.hosts = append(s.hosts, h)
		s.free[h.HostID] = free(h)
		for _, m := range h.Machines {
			if m.Running() {
				s.runs[m.UUID] = h.HostID
			}
		}
	}
	return s
}

// place finds a host for m and takes its memory there; the message says what stood in the way.
func (s *state) place(m d.Machine, prefer string, byRules bool) (d.Inventory, d.Msg, bool) {
	var room []string
	hosts := slices.Clone(s.hosts)
	slices.SortStableFunc(hosts, func(a, b d.Inventory) int {
		if (a.HostID == prefer) != (b.HostID == prefer) {
			if a.HostID == prefer {
				return -1
			}
			return 1
		}
		return cmp.Compare(s.free[b.HostID], s.free[a.HostID])
	})
	why := d.M("No other host has {n} MiB of memory free.", "n", m.MemMiB)
	if len(hosts) == 0 {
		why = d.M("There is no other host.")
	}
	for _, h := range hosts {
		if s.free[h.HostID] < m.MemMiB {
			continue
		}
		if n := missingNetwork(m, h); n != "" {
			why = d.M("The hosts with room do not have its network {network}.", "network", n)
			continue
		}
		room = append(room, h.HostID)
	}
	if byRules && len(room) > 0 {
		allowed, preferred := placement.FilterHATargets(s.w.Rules, m.UUID, room, s.runs)
		if len(preferred) > 0 {
			allowed = preferred
		}
		if len(allowed) == 0 {
			return d.Inventory{}, d.M("A placement rule forbids every host with room."), false
		}
		room = allowed
	}
	if len(room) == 0 {
		return d.Inventory{}, why, false
	}
	s.free[room[0]] -= m.MemMiB
	s.runs[m.UUID] = room[0]
	i := slices.IndexFunc(s.hosts, func(h d.Inventory) bool { return h.HostID == room[0] })
	return s.hosts[i], d.Msg{}, true
}

func missingNetwork(m d.Machine, h d.Inventory) string {
	for _, n := range m.NICs {
		if n.Network != "" && !slices.ContainsFunc(h.Networks, func(x d.Network) bool { return x.Name == n.Network }) {
			return n.Network
		}
	}
	return ""
}

func running(i d.Inventory) []d.Machine {
	var out []d.Machine
	for _, m := range i.Machines {
		if m.Running() {
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b d.Machine) int {
		return cmp.Or(cmp.Compare(b.MemMiB, a.MemMiB), strings.Compare(a.Name, b.Name))
	})
	return out
}

// tied says why a machine cannot leave its host at all.
func tied(m d.Machine, sudden bool) (d.Msg, bool) {
	switch {
	case m.Hostdevs > 0:
		return d.M("It uses a device of its host."), true
	case m.Container:
		return d.M("It is a container, and those do not move while they run."), true
	case m.Linked:
		return d.M("It is a linked clone and needs the template on its host."), true
	case sudden && !m.OnShared():
		return d.M("Its disk is on its host only."), true
	}
	return d.Msg{}, false
}

func (w World) policy(uuid string) (ha.VMPolicy, int, bool) {
	for i, p := range w.HA.Policies {
		if p.Enabled && strings.EqualFold(p.UUID, uuid) {
			return p, i, true
		}
	}
	return ha.VMPolicy{}, len(w.HA.Policies), false
}

// quorum counts the votes that are left without one member.
func (w World) quorum() Quorum {
	q := Quorum{Total: w.HA.Members, Votes: w.HA.Members - 1 - len(w.Silent)}
	if w.HA.Witness {
		q.Total++
		q.Votes++
	}
	q.Need = q.Total/2 + 1
	q.Kept = q.Votes >= q.Need
	return q
}

// Simulate plans the loss of t.
func Simulate(w World, t Target) (Result, error) {
	i := slices.IndexFunc(w.Hosts, func(h d.Inventory) bool { return h.HostID == t.Host })
	if i < 0 {
		return Result{}, ErrNotFound
	}
	r := Result{Stops: []Fate{}, Moves: []Fate{}, Cut: []Fate{}, Off: []string{}, Hosts: []After{}, Services: []d.Msg{}, Backups: []d.Msg{}, Advice: []d.Msg{}, Silent: append([]string{}, w.Silent...)}
	switch t.Kind {
	case "host":
		w.host(&r, w.Hosts[i], t.Planned)
	case "pool":
		p, ok := w.Hosts[i].PoolByName(t.Name)
		if !ok {
			return Result{}, ErrNotFound
		}
		w.pool(&r, w.Hosts[i], p)
	case "network":
		n := slices.IndexFunc(w.Hosts[i].Networks, func(n d.Network) bool { return n.Name == t.Name })
		if n < 0 {
			return Result{}, ErrNotFound
		}
		w.network(&r, w.Hosts[i], w.Hosts[i].Networks[n])
	default:
		return Result{}, ErrNotFound
	}
	return r, nil
}

func (w World) host(r *Result, h d.Inventory, planned bool) {
	s := w.without(h.HostID)
	q := w.quorum()
	if w.HA.Members > 1 {
		r.Quorum = &q
	}
	list := running(h)
	if !planned { // high availability starts the important ones first
		slices.SortStableFunc(list, func(a, b d.Machine) int {
			_, x, _ := w.policy(a.UUID)
			_, y, _ := w.policy(b.UUID)
			return cmp.Compare(x, y)
		})
	}
	for _, m := range list {
		f := Fate{UUID: m.UUID, Name: m.Name, Host: h.Host, MemMiB: m.MemMiB}
		stop := func(why d.Msg) {
			f.Why = why
			if at, ok := h.Backups.Last[m.UUID]; ok && w.outlives(h, d.Pool{}) {
				f.Backup = &at
			}
			r.Stops = append(r.Stops, f)
		}
		if why, no := tied(m, !planned); no {
			stop(why)
			continue
		}
		p, _, protected := w.policy(m.UUID)
		if !planned {
			switch {
			case !protected:
				stop(d.M("It is not protected by high availability."))
				continue
			case !w.HA.On:
				stop(d.M("High availability only reports failures here; restarting by itself is switched off."))
				continue
			case !q.Kept:
				stop(d.M("The hosts that are left have no majority, so nothing is started there."))
				continue
			}
		}
		to, why, ok := s.place(m, p.TargetNode, true)
		if !ok {
			stop(why)
			continue
		}
		f.To = to.Host
		f.Why = d.M("Is moved there while it runs.")
		if !planned {
			f.Why = d.M("Is started again there after a short outage.")
			if !w.HA.Fenced[h.HostID] {
				f.Why = d.M("Is started again there once somebody confirms that the host is off.")
			}
		}
		r.Moves = append(r.Moves, f)
	}
	for _, m := range h.Machines {
		if !m.Running() && !m.Template {
			r.Off = append(r.Off, m.Name)
		}
	}
	s.after(r)
	r.Next = s.worst()

	for _, f := range h.Forwards {
		r.Services = append(r.Services, w.port(h, f))
	}
	if h.Zone != "" {
		r.Services = append(r.Services, d.M("The DNS zone {zone} is not answered by this host any more.", "zone", h.Zone))
	}
	for _, n := range h.Networks {
		if n.VNI > 0 && n.Subnet != "" && len(w.Hosts) > 1 {
			r.Services = append(r.Services, d.M("The overlay network {network} loses its gateway and DHCP server, on every host.", "network", n.Name))
		}
	}
	if n := schedules(h); n > 0 {
		r.Backups = append(r.Backups, d.M("{n} backup schedules of this host do not run.", "n", n))
	}
	if h.Backups.Dir != "" && len(h.Backups.Last) > 0 && !w.outlives(h, d.Pool{}) {
		if h.Backups.Offsite != "" {
			r.Backups = append(r.Backups, d.M("The backups of {n} machines are on this host; only the copies elsewhere ({where}) are left.", "n", len(h.Backups.Last), "where", h.Backups.Offsite))
		} else {
			r.Backups = append(r.Backups, d.M("The backups of {n} machines are on this host only and are out of reach.", "n", len(h.Backups.Last)))
			r.Advice = append(r.Advice, d.M("Keep backups outside the host whose machines they are of: on network storage, or as off-site copies."))
		}
	}
	for _, o := range w.Hosts {
		for _, x := range o.Replications {
			switch {
			case !x.Enabled:
			case o.HostID == h.HostID:
				r.Backups = append(r.Backups, d.M("The replication of {source} to {host} stops.", "source", x.Source, "host", x.TargetHost))
			case strings.EqualFold(x.TargetHost, h.Host) || slices.Contains(h.Addresses, x.TargetHost):
				r.Backups = append(r.Backups, d.M("The replication of {source} from {host} loses its target.", "source", x.Source, "host", o.Host))
			}
		}
	}
	if len(r.Stops) > 0 && !planned && len(w.Hosts) > 1 {
		var local, open int
		for _, m := range list {
			if _, _, ok := w.policy(m.UUID); !ok {
				open++
			}
			if !m.OnShared() && !m.Container {
				local++
			}
		}
		if open > 0 {
			r.Advice = append(r.Advice, d.M("Protect the important machines with high availability: {n} of them are not.", "n", open))
		}
		if local > 0 {
			r.Advice = append(r.Advice, d.M("Machines whose disks are on one host only cannot start elsewhere: move the disks to shared storage or replicate them."))
		}
	}
	if len(r.Moves) > 0 && !planned && !w.HA.Fenced[h.HostID] {
		r.Advice = append(r.Advice, d.M("Set up a fence agent or the watchdog for this host, so its machines are restarted without a person."))
	}
	if planned && len(r.Moves) > 0 {
		r.Advice = append(r.Advice, d.M("Move the machines away first; switching the host off now would stop them."))
	}
	r.Summary = r.sum(len(list))
}

func (r Result) sum(n int) d.Msg {
	switch {
	case n == 0:
		return d.M("No running machine is affected.")
	case len(r.Stops) == 0:
		return d.M("All {n} running machines go on: the other hosts have room for them.", "n", n)
	case len(r.Moves) == 0:
		return d.M("{n} running machines stop.", "n", len(r.Stops))
	}
	return d.M("{stops} running machines stop, {moves} go on elsewhere.", "stops", len(r.Stops), "moves", len(r.Moves))
}

// outlives: the backups of h are still there without the host (gone.Name == "") or the pool.
func (w World) outlives(h d.Inventory, gone d.Pool) bool {
	p, inPool := h.PoolByName(h.Backups.Pool)
	if gone.Name != "" {
		return !(inPool && (p.Name == gone.Name || d.SamePool(p, gone)))
	}
	return h.Backups.Remote || (inPool && p.Shared)
}

func schedules(h d.Inventory) int {
	n := 0
	for _, x := range h.Backups.Schedules {
		if x.Enabled && x.Kind == "backup" {
			n++
		}
	}
	return n
}

func (w World) port(h d.Inventory, f d.Forward) d.Msg {
	to := f.To
	if m, ok := h.MachineByID(f.Machine); ok {
		to = m.Name
	}
	return d.M("Port {port}/{protocol} of {host} no longer leads to {machine}.", "port", f.HostPort, "protocol", f.Protocol, "host", h.Host, "machine", cmp.Or(to, "?"))
}

func (s *state) after(r *Result) {
	for _, h := range s.hosts {
		a := After{ID: h.HostID, Name: h.Host, MemMiB: h.MemMiB, FreeNow: free(h), Free: s.free[h.HostID]}
		for _, m := range r.Moves {
			if m.To == h.Host {
				a.Arrive++
			}
		}
		r.Hosts = append(r.Hosts, a)
	}
}

// worst is the further host failure that would hurt most, after what was already placed.
func (s *state) worst() *Death {
	where := map[string][]d.Machine{}
	for _, h := range s.w.Hosts {
		for _, m := range h.Machines {
			if at, ok := s.runs[m.UUID]; ok {
				where[at] = append(where[at], m)
			}
		}
	}
	var bad *Death
	for _, h := range s.hosts {
		rest := &state{w: s.w, free: map[string]uint64{}, runs: map[string]string{}}
		for _, o := range s.hosts {
			if o.HostID != h.HostID {
				rest.hosts = append(rest.hosts, o)
				rest.free[o.HostID] = s.free[o.HostID]
			}
		}
		x := rest.death(h, where[h.HostID])
		if bad == nil || x.ShortMiB > bad.ShortMiB || x.ShortMiB == bad.ShortMiB && len(x.Stay) > len(bad.Stay) {
			bad = &x
		}
	}
	return bad
}

// death: would s (what is left) have room for the machines of h?
func (s *state) death(h d.Inventory, list []d.Machine) Death {
	x := Death{HostID: h.HostID, Host: h.Host, NoRoom: []string{}, Stay: []Fate{}, Machines: len(list)}
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b d.Machine) int { return cmp.Compare(b.MemMiB, a.MemMiB) })
	for _, m := range list {
		x.MemMiB += m.MemMiB
		why, no := tied(m, true)
		if _, _, ok := s.w.policy(m.UUID); !no && !ok {
			why, no = d.M("It is not protected by high availability."), true
		}
		if no {
			x.Stay = append(x.Stay, Fate{UUID: m.UUID, Name: m.Name, Host: h.Host, MemMiB: m.MemMiB, Why: why})
		}
		// Room is asked for all of them: a machine that cannot restart by itself now can
		// still be restored from its backup.
		if _, _, ok := s.place(m, "", false); !ok {
			x.NoRoom = append(x.NoRoom, m.Name)
			x.ShortMiB += m.MemMiB
		}
	}
	x.Fits = len(x.NoRoom) == 0
	return x
}

// Enough answers whether the others have room when any one host dies.
func Enough(w World) Capacity {
	c := Capacity{Enough: len(w.Hosts) > 1, Hosts: []Death{}, Silent: append([]string{}, w.Silent...)}
	for _, h := range w.Hosts {
		x := w.without(h.HostID).death(h, running(h))
		c.Enough = c.Enough && x.Fits
		c.Hosts = append(c.Hosts, x)
	}
	slices.SortStableFunc(c.Hosts, func(a, b Death) int {
		return cmp.Or(cmp.Compare(b.ShortMiB, a.ShortMiB), cmp.Compare(len(b.Stay), len(a.Stay)))
	})
	switch {
	case len(w.Hosts) < 2:
		c.Summary = d.M("There is only one host: when it dies, everything stops.")
	case c.Enough:
		c.Summary = d.M("Yes: when any one host dies, the others have the memory for its machines.")
	default:
		c.Summary = d.M("No: when {host} dies, {size} of memory are missing on the others.", "host", c.Hosts[0].Host, "size", d.Bytes(float64(c.Hosts[0].ShortMiB)*(1<<20)))
	}
	return c
}

func (w World) pool(r *Result, at d.Inventory, gone d.Pool) {
	n := 0
	for _, h := range w.Hosts {
		p, ok := h.PoolByName(gone.Name)
		if !ok || (h.HostID != at.HostID && !d.SamePool(p, gone)) {
			continue
		}
		for _, m := range h.Machines {
			if !slices.ContainsFunc(m.Disks, func(k d.Disk) bool { return k.Pool == p.Name && !k.CDROM }) {
				continue
			}
			if !m.Running() {
				if !m.Template {
					r.Off = append(r.Off, m.Name)
				}
				continue
			}
			n++
			f := Fate{UUID: m.UUID, Name: m.Name, Host: h.Host, MemMiB: m.MemMiB, Why: d.M("A disk of it is in the pool: it stops at its next write.")}
			if last, ok := h.Backups.Last[m.UUID]; ok && w.outlives(h, gone) {
				f.Backup = &last
			}
			r.Stops = append(r.Stops, f)
			for _, x := range h.Forwards {
				if x.Machine == m.UUID {
					r.Services = append(r.Services, w.port(h, x))
				}
			}
		}
		if h.Backups.Dir != "" && !w.outlives(h, gone) {
			r.Backups = append(r.Backups, d.M("The backups of {host} are in this pool: they are gone with it, and new ones fail.", "host", h.Host))
			if h.Backups.Offsite == "" {
				r.Advice = append(r.Advice, d.M("Keep the backups in another place than the disks they are of."))
			}
		}
	}
	if slices.ContainsFunc(r.Stops, func(f Fate) bool { return f.Backup == nil }) {
		r.Advice = append(r.Advice, d.M("Machines without a backup outside this pool would be lost; back them up."))
	}
	w.without("\x00").after(r)
	r.Summary = r.sum(n)
}

func (w World) network(r *Result, at d.Inventory, gone d.Network) {
	n := 0
	for _, h := range w.Hosts {
		if h.HostID != at.HostID && !(gone.ClusterWide && slices.ContainsFunc(h.Networks, func(x d.Network) bool { return x.Name == gone.Name && x.ClusterWide })) {
			continue
		}
		for _, m := range h.Machines {
			on, other := false, false
			for _, c := range m.NICs {
				if c.Network == gone.Name {
					on = true
				} else {
					other = true
				}
			}
			if !on || !m.Running() {
				continue
			}
			n++
			why := d.M("It keeps running but nobody reaches it: this is its only network.")
			if other {
				why = d.M("It loses this network and keeps its others.")
			}
			r.Cut = append(r.Cut, Fate{UUID: m.UUID, Name: m.Name, Host: h.Host, MemMiB: m.MemMiB, Why: why})
		}
		for _, f := range h.Forwards {
			if f.Network == gone.Name {
				r.Services = append(r.Services, w.port(h, f))
			}
		}
	}
	w.without("\x00").after(r)
	r.Summary = d.M("No running machine is affected.")
	if n > 0 {
		r.Summary = d.M("{n} running machines lose this network; none of them stops.", "n", n)
	}
}
