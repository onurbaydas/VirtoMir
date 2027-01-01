// Package power switches hosts off that have nothing to do and on again when the others fill
// up. It only knows the rules and the network cards; internal/api/resilience_power.go asks
// the members and acts.
package power

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

const (
	// WakeAbove is how full (memory or CPU, percent) the hosts that are on may get before
	// another one is started. SleepBelow is what has to hold without a host before it is
	// switched off; the gap keeps hosts from going on and off in turn.
	WakeAbove  = 80.0
	SleepBelow = 60.0
	// Settle is the time after a change in which nothing else happens by itself.
	Settle = 15 * time.Minute
	// GatherAgain keeps the same host from being emptied over and over.
	GatherAgain = 12 * time.Hour
	// WakeTimeout is how long a server may take to start and answer.
	WakeTimeout = 12 * time.Minute
)

// Card is a network card that can switch its host on.
type Card struct {
	Name string `json:"name"`
	MAC  string `json:"mac"`
}

// Host is what the members remember about one of them.
type Host struct {
	// MaySleep: an admin allowed that VirtoMir switches it off by itself.
	MaySleep bool   `json:"maySleep,omitempty"`
	Cards    []Card `json:"cards,omitempty"`
	// Asleep: VirtoMir switched it off at Since, when it ran the boot Boot.
	Asleep bool      `json:"asleep,omitempty"`
	Since  time.Time `json:"since,omitzero"`
	By     string    `json:"by,omitempty"`
	Boot   string    `json:"boot,omitempty"`
	// WakeAsked is when VirtoMir last tried to switch it on, Proven whether that ever worked.
	WakeAsked time.Time `json:"wakeAsked,omitzero"`
	Proven    bool      `json:"proven,omitempty"`
	// GatherTried is when its machines were last moved away by itself to switch it off.
	GatherTried time.Time `json:"gatherTried,omitzero"`
}

// Book is the same on every member.
type Book struct {
	Auto        bool `json:"auto"`
	IdleMinutes int  `json:"idleMinutes"`
	// Gather: machines may be moved together so that a host gets empty.
	Gather  bool            `json:"gather,omitempty"`
	Changed time.Time       `json:"changed,omitzero"` // the last time a host went off or on
	Hosts   map[string]Host `json:"hosts"`
}

// CheckBook fills in defaults and refuses what makes no sense.
func CheckBook(b *Book) error {
	if b.IdleMinutes == 0 {
		b.IdleMinutes = 60
	}
	if b.IdleMinutes < 15 || b.IdleMinutes > 7*24*60 {
		return shared.Invalidf("a host has to be idle for at least 15 minutes and at most a week before it is switched off")
	}
	if b.Hosts == nil {
		b.Hosts = map[string]Host{}
	}
	return nil
}

// State is one member right now.
type State struct {
	ID, Name string
	// Awake: it answers.
	Awake bool
	// Blockers say why it cannot be switched off; IdleSince is when the last one went away.
	Blockers  []string
	IdleSince time.Time
	// Machines run on it; OnlyMachines: they are all that keeps it on, and they can move.
	Machines            int
	OnlyMachines        bool
	CPUPct              float64
	MemUsedB, MemTotalB uint64
}

// Action is what should happen next.
type Action struct {
	Sleep bool   // false: wake
	Empty bool   // move its machines away first
	Host  string // "": nothing
	Why   string
}

// load is the use of the hosts that are on; ok is false when one of them does not say.
func load(hosts []State, without string) (cpu, mem float64, ok bool) {
	var used, total uint64
	n := 0
	for _, h := range hosts {
		if !h.Awake || h.ID == without {
			continue
		}
		if h.MemTotalB == 0 {
			return 0, 0, false
		}
		n++
		cpu += h.CPUPct
		used += h.MemUsedB
		total += h.MemTotalB
	}
	if n == 0 {
		return 0, 0, false
	}
	return cpu / float64(n), float64(used) / float64(total) * 100, true
}

// Coordinator decides for everyone: the first member that answers. It never goes off by
// itself, so one host always stays on.
func Coordinator(hosts []State) string {
	first := ""
	for _, h := range hosts {
		if h.Awake && (first == "" || h.ID < first) {
			first = h.ID
		}
	}
	return first
}

// Decide says what should happen by itself, one step at a time.
func Decide(b Book, hosts []State, now time.Time) Action {
	if !b.Auto || now.Sub(b.Changed) < Settle {
		return Action{}
	}
	hosts = slices.Clone(hosts)
	slices.SortFunc(hosts, func(x, y State) int { return strings.Compare(x.ID, y.ID) })
	cpu, mem, ok := load(hosts, "")
	if !ok {
		return Action{}
	}
	if cpu > WakeAbove || mem > WakeAbove {
		for _, h := range hosts {
			if r := b.Hosts[h.ID]; !h.Awake && r.Asleep && r.MaySleep && now.Sub(r.WakeAsked) > WakeTimeout {
				return Action{Host: h.ID, Why: fmt.Sprintf("the hosts that are on use %.0f%% of their CPUs and %.0f%% of their memory", cpu, mem)}
			}
		}
		return Action{}
	}
	for _, h := range hosts {
		if !h.Awake && !b.Hosts[h.ID].Asleep {
			return Action{} // a member is missing: the others may be needed
		}
	}
	lead := Coordinator(hosts)
	best := Action{}
	var since time.Time
	for _, h := range hosts {
		r := b.Hosts[h.ID]
		if h.ID == lead || !h.Awake || !r.MaySleep || !r.Proven || len(h.Blockers) > 0 || h.IdleSince.IsZero() ||
			now.Sub(h.IdleSince) < time.Duration(b.IdleMinutes)*time.Minute {
			continue
		}
		if cpu, mem, ok := load(hosts, h.ID); !ok || cpu > SleepBelow || mem > SleepBelow {
			continue
		}
		if best.Host == "" || h.IdleSince.Before(since) {
			best, since = Action{Sleep: true, Host: h.ID, Why: fmt.Sprintf("nothing ran on it since %s", h.IdleSince.Local().Format("2 Jan 15:04"))}, h.IdleSince
		}
	}
	return best
}

// Gather says which host to empty and switch off when none is empty: the one with the least to
// move, once the others could have carried everything for as long as an idle host waits. calm
// remembers since when that has been so, per host; the caller keeps it between calls.
func Gather(b Book, hosts []State, calm map[string]time.Time, now time.Time) Action {
	fits := map[string]State{}
	if b.Auto && b.Gather && !slices.ContainsFunc(hosts, func(h State) bool { return !h.Awake && !b.Hosts[h.ID].Asleep }) {
		lead := Coordinator(hosts)
		for _, h := range hosts {
			r := b.Hosts[h.ID]
			if !h.Awake || h.ID == lead || !r.MaySleep || !r.Proven {
				continue
			}
			if len(h.Blockers) == 0 {
				fits = nil // an empty one goes first
				break
			}
			if h.OnlyMachines && h.Machines > 0 && carried(hosts, h.ID) {
				fits[h.ID] = h
			}
		}
	}
	for id := range calm {
		if _, ok := fits[id]; !ok {
			delete(calm, id)
		}
	}
	var best *State
	for id, h := range fits {
		if calm[id].IsZero() {
			calm[id] = now
		}
		if now.Sub(calm[id]) < time.Duration(b.IdleMinutes)*time.Minute || now.Sub(b.Hosts[id].GatherTried) < GatherAgain {
			continue
		}
		if best == nil || h.MemUsedB < best.MemUsedB || h.MemUsedB == best.MemUsedB && h.ID < best.ID {
			best = &h
		}
	}
	if best == nil || now.Sub(b.Changed) < Settle {
		return Action{}
	}
	return Action{Sleep: true, Empty: true, Host: best.ID, Why: fmt.Sprintf("the others can carry its %d machines", best.Machines)}
}

// carried: the other hosts stay below SleepBelow with everything id does now. All of its memory
// counts, its own system's too: rather too much than too little.
func carried(hosts []State, id string) bool {
	var cpu float64
	var used, total uint64
	n := 0
	for _, h := range hosts {
		if !h.Awake {
			continue
		}
		if h.MemTotalB == 0 {
			return false
		}
		cpu += h.CPUPct
		used += h.MemUsedB
		if h.ID != id {
			n++
			total += h.MemTotalB
		}
	}
	return n > 0 && cpu/float64(n) <= SleepBelow && float64(used)/float64(total)*100 <= SleepBelow
}

// Back settles the entry of the host this runs on: it is on, so it does not sleep. ok is
// false when there is nothing to change. A host that was marked but still runs the same boot
// was never switched off.
func Back(h Host, boot string, now time.Time) (Host, bool) {
	if !h.Asleep || now.Sub(h.Since) < 5*time.Minute && h.Boot == boot {
		return h, false // off, or about to go off
	}
	if h.Boot != boot && h.WakeAsked.After(h.Since) {
		h.Proven = true
	}
	h.Asleep, h.By, h.Since = false, "", now.UTC()
	return h, true
}

// services that other hosts or people may be using, by the start of their unit's name.
var services = []struct{ unit, what string }{
	{"ceph-osd@", "Ceph disks"}, {"ceph-mon@", "a Ceph monitor"}, {"ceph-mgr@", "a Ceph manager"}, {"ceph-mds@", "a Ceph file server"},
	{"linstor-", "LINSTOR"}, {"glusterd.", "GlusterFS"}, {"nfs-server.", "an NFS server"}, {"nfs-kernel-server.", "an NFS server"},
	{"smb.", "a file server (Samba)"}, {"smbd.", "a file server (Samba)"}, {"target.", "an iSCSI target"}, {"tgt.", "an iSCSI target"},
	{"corosync.", "another cluster (corosync)"}, {"kubelet.", "a Kubernetes node"}, {"k3s", "a Kubernetes node"},
	{"postgresql", "a database"}, {"mysql", "a database"}, {"mariadb", "a database"}, {"mongod.", "a database"},
	{"nginx.", "a web server"}, {"apache2.", "a web server"}, {"httpd.", "a web server"}, {"caddy.", "a web server"}, {"haproxy.", "a load balancer"},
	{"named.", "a DNS server"}, {"bind9.", "a DNS server"}, {"wg-quick@", "a VPN"}, {"openvpn", "a VPN"}, {"frr.", "a router (FRR)"},
}

// ServicesIn names what others may be using, from `systemctl list-units --plain --no-legend`.
func ServicesIn(units string) []string {
	var out []string
	for line := range strings.Lines(units) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		for _, s := range services {
			if strings.HasPrefix(f[0], s.unit) && !slices.Contains(out, s.what) {
				out = append(out, s.what)
			}
		}
	}
	return out
}
