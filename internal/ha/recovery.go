package ha

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// fenceRetry is how long the coordinator waits before trying a failed fence again.
const fenceRetry = 30 * time.Second

// watchdogMargin is added to a dead member's watchdog timeout before it counts as reset.
const watchdogMargin = 15 * time.Second

// recoverDead runs on the coordinator: for every member silent longer than the failover
// timeout that ran protected machines, make sure it is off, then restart its machines.
func (m *Manager) recoverDead(ctx context.Context, cfg Config, members []Node, self string) {
	timeout := time.Duration(cfg.FailoverTimeoutSec) * time.Second
	now := m.now()
	for _, n := range members {
		if n.ID == self {
			continue
		}
		m.mu.Lock()
		last, seenOnce := m.seen[n.ID]
		if !seenOnce {
			// Not heard from since this daemon started: count the timeout from our start
			// rather than fencing a member that only missed the first heartbeat.
			last = m.started
		}
		dead := now.Sub(last) > timeout
		victims := m.victimsLocked(cfg, n.ID)
		rc := m.recoveries[n.ID]
		busy := rc != nil && (rc.state == "fencing" || rc.state == "restarting" || rc.state == "done")
		m.mu.Unlock()
		if !dead || len(victims) == 0 || busy {
			continue
		}
		if rc == nil {
			rc = &recovery{since: now}
			m.mu.Lock()
			m.recoveries[n.ID] = rc
			m.event("error", n.Name, "", "Host stopped answering %s ago; %d protected machine(s) ran there", now.Sub(last).Round(time.Second), len(victims))
			m.mu.Unlock()
		}
		if !cfg.AutoFailover {
			m.note(rc, n.Name, "waiting-auto", "warn", "Automatic failover is off: the machines of %s are not restarted elsewhere", n.Name)
			continue
		}
		if m.fenced(cfg, n, rc, last) {
			m.mu.Lock()
			rc.state = "restarting"
			m.mu.Unlock()
			go m.restart(context.WithoutCancel(ctx), cfg, n, victims, rc)
			continue
		}
		if a, ok := m.store.Agent(n.ID); ok && a.Driver != "manual" && !now.Before(rc.next) {
			// A BMC that does not answer takes its time (that of every host, when a whole site
			// is down). The heartbeat goes on meanwhile, or this host's own watchdog would bite.
			m.mu.Lock()
			rc.state = "fencing"
			m.mu.Unlock()
			go m.fence(context.WithoutCancel(ctx), cfg, n, a, victims, rc)
		}
	}
}

// note sets a waiting state and records it once.
func (m *Manager) note(rc *recovery, node, state, level, format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rc.state = state
	if rc.noted != state {
		rc.noted = state
		m.event(level, node, "", format, args...)
	}
}

// victimsLocked is the protected machines a member ran at its last report, most important first.
func (m *Manager) victimsLocked(cfg Config, nodeID string) []Replica {
	var out []Replica
	for _, r := range m.replicas {
		if p, ok := cfg.VMPolicies[r.UUID]; ok && p.Enabled && r.Owner == nodeID && r.Running {
			out = append(out, r)
		}
	}
	sortVictims(cfg, out)
	return out
}

func sortVictims(cfg Config, out []Replica) {
	sort.Slice(out, func(i, j int) bool {
		pi, pj := cfg.VMPolicies[out[i].UUID], cfg.VMPolicies[out[j].UUID]
		if wi, wj := priorityWeight[pi.Priority], priorityWeight[pj.Priority]; wi != wj {
			return wi < wj
		}
		return out[i].Name < out[j].Name
	})
}

// fence switches a dead member off through its BMC, then restarts its machines.
func (m *Manager) fence(ctx context.Context, cfg Config, n Node, a FenceAgent, victims []Replica, rc *recovery) {
	a.NodeID = n.ID
	c, cancel := context.WithTimeout(ctx, 2*time.Minute)
	res, err := m.fencer.Fence(c, a, FenceOff)
	cancel()
	m.mu.Lock()
	rc.fence = &res
	if err != nil {
		rc.state, rc.next, rc.unfenced = "failed", m.now().Add(fenceRetry), true
		m.event("error", n.Name, "", "Fencing failed, machines are NOT restarted (retry in %s): %v", fenceRetry, err)
		m.mu.Unlock()
		return
	}
	m.event("warn", n.Name, "", "Fenced: %s", res.Message)
	if !m.quorum.Quorate || m.quorum.Coordinator != m.transport.SelfID() {
		rc.state = "" // whoever coordinates now asks the BMC again and hears that it is off
		m.mu.Unlock()
		return
	}
	rc.state = "restarting"
	m.mu.Unlock()
	m.restart(ctx, cfg, n, victims, rc)
}

// fenced decides whether a dead member is certainly off without its BMC: an admin confirmed
// it, or its armed watchdog has had time to reset it. With a BMC, that is only asked once the
// BMC failed: one that lost its power together with the host never answers.
func (m *Manager) fenced(cfg Config, n Node, rc *recovery, last time.Time) bool {
	now := m.now()
	m.mu.Lock()
	_, confirmed := m.confirmed[n.ID]
	rep, hasRep := m.reports[n.ID]
	unfenced := rc.unfenced
	m.mu.Unlock()
	if confirmed {
		return true
	}
	if a, ok := m.store.Agent(n.ID); ok && a.Driver != "manual" && (!unfenced || !hasRep || !rep.WatchdogArmed) {
		return false
	}
	if hasRep && rep.WatchdogArmed {
		if m.othersMayHaveQuorum(cfg, now) {
			m.note(rc, n.Name, "waiting-confirmation", "error",
				"%s may still run with quorum on its side (the members it can reach plus the witness), so its watchdog proves nothing: power it off or give it a fence agent, then confirm on the HA page", n.Name)
			return false
		}
		wd := time.Duration(max(rep.WatchdogTimeoutSec, 1)) * time.Second
		safe := last.Add(time.Duration(cfg.FailoverTimeoutSec)*time.Second + wd + watchdogMargin)
		if now.Before(safe) {
			m.note(rc, n.Name, "waiting-watchdog", "warn", "Waiting until %s for the watchdog of %s to have reset it", safe.Format(time.TimeOnly), n.Name)
			return false
		}
		m.mu.Lock()
		m.event("warn", n.Name, "", "Its watchdog has reset the host by now (armed, %s timeout)", wd)
		m.mu.Unlock()
		return true
	}
	m.note(rc, n.Name, "waiting-confirmation", "error",
		"%s has no fence agent and no armed watchdog: make sure it is powered off, then confirm it on the HA page", n.Name)
	return false
}

// othersMayHaveQuorum reports whether the members this one cannot see, together with the
// witness, could hold quorum on their side of a split. A TCP witness answers everyone who
// reaches it, so in an even split both sides count it; an armed watchdog on the other side
// then keeps being petted and never resets that host. A lease witness whose lease this
// member holds gives the other side nothing until this member stops renewing it.
func (m *Manager) othersMayHaveQuorum(cfg Config, now time.Time) bool {
	members := m.transport.Members()
	self := m.transport.SelfID()
	timeout := time.Duration(cfg.FailoverTimeoutSec) * time.Second
	m.mu.Lock()
	unseen := 0
	for _, n := range members {
		last, ok := m.seen[n.ID]
		if !ok {
			last = m.started
		}
		if n.ID != self && now.Sub(last) > timeout {
			unseen++
		}
	}
	weHoldLease := IsLeaseWitness(cfg.Witness) && m.quorum.WitnessReachable
	m.mu.Unlock()
	total, theirs := len(members), unseen
	if cfg.Witness != "" && len(members) > 1 {
		total++
		if !weHoldLease {
			theirs++
		}
	}
	return theirs >= total/2+1
}

// restart starts a dead member's machines on survivors, most important first.
func (m *Manager) restart(ctx context.Context, cfg Config, dead Node, victims []Replica, rc *recovery) {
	failed := 0
	for i, r := range victims {
		p := cfg.VMPolicies[r.UUID]
		if i > 0 && p.RestartDelaySec > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(p.RestartDelaySec) * time.Second):
			}
		}
		if err := m.restartOne(ctx, cfg, dead, r, p); err != nil {
			failed++
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if failed > 0 {
		rc.state = "failed"
		m.event("error", dead.Name, "", "Recovery finished: %d of %d machine(s) could not be restarted", failed, len(victims))
		return
	}
	rc.state = "done"
	m.event("info", dead.Name, "", "Recovery finished: all %d machine(s) run elsewhere", len(victims))
}

func (m *Manager) restartOne(ctx context.Context, cfg Config, dead Node, r Replica, p VMPolicy) error {
	targets := m.targets(cfg, dead.ID, r, p)
	if len(targets) == 0 {
		m.mu.Lock()
		m.event("error", dead.Name, r.Name, "No member has room for %s (%d MiB)", r.Name, r.MemoryKiB>>10)
		m.mu.Unlock()
		return errors.New("no target")
	}
	tries := min(len(targets), max(p.MaxRetries, 1))
	var lastErr error
	for _, t := range targets[:tries] {
		next := r
		next.Epoch, next.Owner, next.OwnerName, next.Updated = r.Epoch+1, t.ID, t.Name, m.now()
		err := m.recoverOn(ctx, t, next)
		if err == nil {
			m.Accept([]Replica{next})
			m.mu.Lock()
			m.event("info", dead.Name, r.Name, "Restarted %s on %s", r.Name, t.Name)
			m.mu.Unlock()
			return nil
		}
		lastErr = err
		m.mu.Lock()
		m.event("error", dead.Name, r.Name, "Could not restart %s on %s: %v", r.Name, t.Name, err)
		if errors.Is(err, ErrUnclear) {
			m.event("error", dead.Name, r.Name, "%s may be running on %s, so it is started nowhere else. Look there and start it by hand if it is not", r.Name, t.Name)
			m.mu.Unlock()
			return err
		}
		m.mu.Unlock()
	}
	return lastErr
}

// ErrUnclear: the member was asked to start the machine but its answer never came, so the
// machine may be running there. Starting it on another member could run it twice.
var ErrUnclear = errors.New("the member did not say whether it started the machine")

const unclearTries = 5

// recoverOn asks t to start r. After an unclear answer the same member is asked again:
// Recover answers at once when the machine already runs there. From then on only a yes
// counts, since a no may come from the first start that is still going on.
func (m *Manager) recoverOn(ctx context.Context, t Node, r Replica) error {
	if t.ID == m.transport.SelfID() {
		return m.Recover(r)
	}
	unclear := false
	for try := 1; ; try++ {
		c, cancel := context.WithTimeout(ctx, 3*time.Minute)
		err := m.transport.Recover(c, t, r)
		cancel()
		unclear = unclear || errors.Is(err, ErrUnclear)
		switch {
		case err == nil, !unclear:
			return err
		case try == unclearTries:
			return fmt.Errorf("%w (%w)", ErrUnclear, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (%w)", ErrUnclear, ctx.Err())
		case <-time.After(m.unclearWait):
		}
	}
}

// outage is what targets plans around.
type outage struct {
	dead map[string]bool
	site string // where the dead member stands; its machines stay there if they can
	// A simulation notes nothing and remembers what it placed so far.
	dry    bool
	placed map[string]string // machine UUID -> member ID
	used   map[string]uint64 // member ID -> KiB
}

func (m *Manager) targets(cfg Config, deadID string, r Replica, p VMPolicy) []Node {
	return m.targetsIn(cfg, outage{dead: map[string]bool{deadID: true}, site: m.sites()[deadID]}, deadID, r, p)
}

// targetsIn orders the members a machine may restart on: its preferred member first, then
// those of its own site, then the others, each by free memory; members without room for it
// are left out.
func (m *Manager) targetsIn(cfg Config, o outage, deadID string, r Replica, p VMPolicy) []Node {
	sites := m.sites()
	timeout := time.Duration(cfg.FailoverTimeoutSec) * time.Second
	self := m.transport.SelfID()
	selfRep := m.LocalReport()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	type cand struct {
		n    Node
		free uint64
	}
	var cs []cand
	for _, n := range m.transport.Members() {
		if o.dead[n.ID] {
			continue
		}
		var rep Report
		if n.ID == self {
			rep = selfRep
		} else {
			t, ok := m.seen[n.ID]
			if !ok || now.Sub(t) > timeout {
				continue
			}
			rep = m.reports[n.ID]
		}
		rep.MemFreeKiB -= min(rep.MemFreeKiB, o.used[n.ID])
		if rep.MemTotalKiB > 0 && rep.MemFreeKiB < r.MemoryKiB {
			continue
		}
		cs = append(cs, cand{n, rep.MemFreeKiB})
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if (cs[i].n.ID == p.TargetNode) != (cs[j].n.ID == p.TargetNode) {
			return cs[i].n.ID == p.TargetNode
		}
		if hi, hj := o.site != "" && sites[cs[i].n.ID] == o.site, o.site != "" && sites[cs[j].n.ID] == o.site; hi != hj {
			return hi
		}
		return cs[i].free > cs[j].free
	})
	out := make([]Node, len(cs))
	for i, c := range cs {
		out[i] = c.n
	}
	if m.FilterTargets != nil && len(out) > 0 {
		runningOn := make(map[string]string, len(m.replicas))
		for u, rep := range m.replicas {
			// What ran on a member that is gone runs nowhere: it must not decide where its
			// partners go.
			t, seen := m.seen[rep.Owner]
			if rep.Running && !o.dead[rep.Owner] && (rep.Owner == self || seen && now.Sub(t) <= timeout) {
				runningOn[u] = rep.Owner
			}
		}
		for u, id := range o.placed {
			runningOn[u] = id
		}
		filtered := m.FilterTargets(r, out, runningOn)
		if o.dry && len(filtered) > 0 {
			out = filtered
		} else if o.dry {
			// Restarted anyway, as in earnest.
		} else if len(filtered) == 0 {
			m.event("warning", m.nameOf(m.transport.Members(), deadID), r.Name, "placement rules cannot be honoured for %s; restarting anyway", r.Name)
		} else {
			kept := make(map[string]bool, len(filtered))
			for _, n := range filtered {
				kept[n.ID] = true
			}
			var skipped []string
			for _, n := range out {
				if !kept[n.ID] {
					name := n.Name
					if name == "" {
						name = n.ID
					}
					skipped = append(skipped, name)
				}
			}
			if len(skipped) > 0 {
				m.event("info", m.nameOf(m.transport.Members(), deadID), r.Name, "placement rules skipped %s for %s", strings.Join(skipped, ", "), r.Name)
			}
			out = filtered
		}
	}
	// A member that is being emptied or is about to restart comes last, not never: running
	// there is still better than not running.
	resting := map[string]bool{}
	for _, id := range selfRep.Maintenance {
		resting[id] = true
	}
	for id, rep := range m.reports {
		if t, ok := m.seen[id]; ok && !o.dead[id] && now.Sub(t) <= timeout {
			for _, h := range rep.Maintenance {
				resting[h] = true
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return !resting[out[i].ID] && resting[out[j].ID] })
	return out
}

// Recover defines (if needed) and starts a machine here on the coordinator's request.
func (m *Manager) Recover(r Replica) error {
	if strings.TrimSpace(r.XML) == "" {
		return errors.New("no definition was sent")
	}
	doms, err := m.hv.ListDomains()
	if err != nil {
		return err
	}
	var existing *virt.Domain
	for i := range doms {
		if strings.EqualFold(doms[i].UUID, r.UUID) {
			existing = &doms[i]
		}
	}
	uuid := r.UUID
	if existing == nil {
		if f, ok := m.hv.(firewalls); ok && r.Firewall != nil {
			if err := f.DefineFirewall(r.UUID, *r.Firewall); err != nil {
				m.log.Warn("ha: firewall", "machine", r.Name, "err", err)
			}
		}
		if uuid, err = m.hv.AdoptDomain(r.XML); err != nil {
			return fmt.Errorf("define: %w", err)
		}
	} else if existing.State == virt.StateRunning || existing.State == virt.StateBlocked {
		m.Accept([]Replica{r})
		return nil // already running here
	}
	_ = m.hv.SetAutostart(uuid, false)
	if err := m.hv.DomainAction(uuid, virt.ActionStart); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	r.Running, r.Updated = true, m.now()
	m.Accept([]Replica{r})
	m.mu.Lock()
	m.event("info", "", r.Name, "Started %s here by HA (epoch %d)", r.Name, r.Epoch)
	m.mu.Unlock()
	return nil
}

// PlanStep is one machine of a simulated failover.
type PlanStep struct {
	Order    int    `json:"order"`
	UUID     string `json:"uuid"`
	Name     string `json:"name"`
	Priority string `json:"priority"`
	DelaySec int    `json:"delaySec"`
	Target   string `json:"target,omitempty"` // member name; empty: nowhere has room
	Problem  string `json:"problem,omitempty"`
}

// Simulation is what would happen if a member, or a whole site, died now.
type Simulation struct {
	Node       Node       `json:"node"`
	Site       string     `json:"site,omitempty"`
	Hosts      []string   `json:"hosts,omitempty"` // names of the members of the site
	Quorate    bool       `json:"quorate"`         // the others keep quorum
	Fencing    string     `json:"fencing"`         // how it would be fenced
	Steps      []PlanStep `json:"steps"`
	CanRecover bool       `json:"canRecover"`
}

// Simulate plans the failover of a member without doing anything.
func (m *Manager) Simulate(nodeID string) (Simulation, error) {
	for _, n := range m.transport.Members() {
		if n.ID == nodeID {
			sim := m.simulate([]Node{n}, "")
			sim.Node = n
			return sim, nil
		}
	}
	return Simulation{}, errors.New("no such member")
}

// SimulateSite plans the loss of a whole site without doing anything.
func (m *Manager) SimulateSite(site string) (Simulation, error) {
	sites := m.sites()
	var gone []Node
	for _, n := range m.transport.Members() {
		if site != "" && sites[n.ID] == site {
			gone = append(gone, n)
		}
	}
	if len(gone) == 0 {
		return Simulation{}, errors.New("no member stands at that site")
	}
	sim := m.simulate(gone, site)
	sim.Site = site
	for _, n := range gone {
		sim.Hosts = append(sim.Hosts, n.Name)
	}
	return sim, nil
}

func (m *Manager) simulate(gone []Node, site string) Simulation {
	cfg := m.store.Config()
	members := m.transport.Members()
	sites := m.sites()
	o := outage{dead: map[string]bool{}, dry: true, placed: map[string]string{}, used: map[string]uint64{}}
	for _, n := range gone {
		o.dead[n.ID] = true
	}
	var sim Simulation
	m.mu.Lock()
	votes, total := 0, max(len(members), 1)
	now := m.now()
	for _, n := range members {
		if !o.dead[n.ID] && (n.ID == m.transport.SelfID() || now.Sub(m.seen[n.ID]) <= time.Duration(cfg.FailoverTimeoutSec)*time.Second) {
			votes++
		}
	}
	if cfg.Witness != "" && len(members) > 1 {
		total++
		// A lease witness votes for the others as soon as the dead side stops renewing.
		if (m.quorum.WitnessReachable || m.witnessUp) && (site == "" || cfg.WitnessSite != site) {
			votes++
		}
	}
	sim.Quorate = votes >= total/2+1
	var victims []Replica
	watchdogs, agents, wait, running := 0, 0, 0, 0
	for _, n := range gone {
		vs := m.victimsLocked(cfg, n.ID)
		victims = append(victims, vs...)
		if site != "" && len(vs) == 0 {
			continue // nothing of it has to be restarted: nobody waits for it
		}
		running++
		if rep, ok := m.reports[n.ID]; ok && rep.WatchdogArmed || n.ID == m.transport.SelfID() && m.watchdog.Armed() {
			watchdogs++
			wait = max(wait, rep.WatchdogTimeoutSec)
			if n.ID == m.transport.SelfID() {
				wait = max(wait, cfg.WatchdogTimeoutSec)
			}
		}
		if a, ok := cfg.FenceAgents[n.ID]; ok && a.Driver != "" && a.Driver != "manual" {
			agents++
			sim.Fencing = "power off through its BMC (" + a.Driver + ")"
		}
	}
	sortVictims(cfg, victims)
	m.mu.Unlock()

	sim.CanRecover = sim.Quorate && cfg.AutoFailover
	split := false
	for _, s := range siteStates(cfg, members, sites, nil) {
		split = split || site != "" && s.Name == site && s.Split
	}
	switch {
	case site == "" && agents > 0:
	case running == 0:
		sim.Fencing = "nothing to fence"
	case watchdogs == running && !split:
		sim.Fencing = fmt.Sprintf("wait for its hardware watchdog (%ds)", wait)
	case site != "":
		// Its BMCs have no power either.
		sim.Fencing, sim.CanRecover = "an admin must confirm that its hosts are off", false
	default:
		sim.Fencing = "an admin must confirm it is off"
	}
	for i, r := range victims {
		p := cfg.VMPolicies[r.UUID]
		o.site = sites[r.Owner]
		st := PlanStep{Order: i + 1, UUID: r.UUID, Name: r.Name, Priority: p.Priority, DelaySec: p.RestartDelaySec}
		if t := m.targetsIn(cfg, o, r.Owner, r, p); len(t) > 0 {
			st.Target = t[0].Name
			o.placed[r.UUID] = t[0].ID
			o.used[t[0].ID] += r.MemoryKiB
		} else {
			st.Problem = "no other member has enough free memory"
			sim.CanRecover = false
		}
		sim.Steps = append(sim.Steps, st)
	}
	return sim
}
