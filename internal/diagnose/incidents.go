package diagnose

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/alerts"
)

// Incident is a group of alerts that are one event.
type Incident struct {
	ID       string          `json:"id"` // the ID of its root alert: stable while more join
	Severity alerts.Severity `json:"severity"`
	Started  time.Time       `json:"started"`
	// Ended is when the last of its alerts was resolved; nil: still on.
	Ended *time.Time `json:"ended,omitempty"`
	// Cause is the likely root cause in a sentence, with how sure it is.
	Cause      Msg `json:"cause"`
	Confidence int `json:"confidence"`
	// Root is the alert that explains the others.
	Root    HostAlert   `json:"root"`
	Alerts  []HostAlert `json:"alerts"` // all of them, oldest first
	Changes []Change    `json:"changes"`
}

// HostAlert is an alert with the member it is from.
type HostAlert struct {
	alerts.Alert
	HostID string `json:"hostId,omitempty"`
	Host   string `json:"host,omitempty"`
}

// together is how far apart the starts of two related alerts may be.
const together = 15 * time.Minute

// rank orders kinds by how much hangs on them: the lowest of a group is its root.
func rank(k alerts.Kind) int {
	switch k {
	case alerts.HypervisorDown, alerts.ServerDown:
		return 0
	case alerts.LibvirtDown:
		return 1
	case alerts.CephHealth, alerts.BGPSession:
		return 2
	case alerts.PoolFree, alerts.ServerDisk:
		return 3
	case alerts.HostMem, alerts.HostCPU:
		return 4
	case alerts.ServerService:
		return 5
	case alerts.VMCrashed, alerts.VMDown:
		return 6
	}
	return 7
}

// needs is what an alert's subject stands on.
type needs struct {
	host, machine string
	pools         []string // "host/pool", or "pool" for shared storage
	ceph          bool
	networks      []string
}

func (a HostAlert) needs(invs map[string]Inventory) needs {
	n := needs{host: a.HostID}
	inv := invs[a.HostID]
	pool := func(name string) string {
		if p, ok := inv.PoolByName(name); ok && p.Shared {
			return p.Type + ":" + p.Name + ":" + p.Source
		}
		return a.HostID + "/" + name
	}
	if a.Kind == alerts.PoolFree {
		id := cmp.Or(a.SubjectID, a.Subject)
		n.pools = []string{pool(id)}
		return n
	}
	m, ok := inv.MachineByID(a.SubjectID)
	if !ok {
		return n
	}
	n.machine = m.UUID
	for _, d := range m.Disks {
		if d.Pool == "" {
			continue
		}
		n.pools = append(n.pools, pool(d.Pool))
		if p, ok := inv.PoolByName(d.Pool); ok && p.Type == "rbd" {
			n.ceph = true
		}
	}
	for _, c := range m.NICs {
		if c.Network != "" {
			n.networks = append(n.networks, a.HostID+"/"+c.Network)
		}
	}
	return n
}

// serverOf: the watched operating system of a machine is called "vm-<uuid>".
func serverOf(a HostAlert) string { return strings.TrimPrefix(a.SubjectID, "vm-") }

// depends reports whether x can be a consequence of y (y the lower rank), and how sure that is.
func depends(x, y HostAlert, nx, ny needs) int {
	if rank(y.Kind) >= rank(x.Kind) {
		return 0
	}
	same := x.HostID == y.HostID
	shares := slices.ContainsFunc(nx.pools, func(p string) bool { return slices.Contains(ny.pools, p) })
	switch y.Kind {
	case alerts.LibvirtDown:
		if same && nx.machine != "" {
			return 92
		}
	case alerts.CephHealth:
		if nx.ceph {
			return 85
		}
	case alerts.PoolFree:
		switch {
		case shares && (x.Kind == alerts.VMCrashed || x.Kind == alerts.VMDown || x.Kind == alerts.VMAnomaly):
			return 86
		case x.Kind == alerts.BackupFailed && same:
			return 62 // the backup folder may well be there
		}
	case alerts.HostMem:
		if same && nx.machine != "" {
			return 72 // the kernel stops the biggest process
		}
		if same && x.Kind == alerts.HostCPU {
			return 55
		}
	case alerts.HostCPU:
		if same && (x.Kind == alerts.VMAnomaly || x.Kind == alerts.VMCPU) {
			return 60
		}
	case alerts.ServerDown, alerts.HypervisorDown:
		if x.SubjectID != "" && serverOf(x) == serverOf(y) {
			return 93
		}
	case alerts.ServerDisk:
		if x.SubjectID != "" && serverOf(x) == serverOf(y) {
			return 84
		}
	case alerts.VMCrashed, alerts.VMDown:
		if x.SubjectID != "" && serverOf(x) == serverOf(y) {
			return 80
		}
	}
	return 0
}

// alike: two alerts nobody caused the other of, but which look like one thing.
func alike(x, y HostAlert, nx, ny needs) bool {
	if x.SubjectID != "" && serverOf(x) == serverOf(y) && x.HostID == y.HostID {
		return true // two troubles of one machine
	}
	if x.Kind != y.Kind {
		return false
	}
	common := func(a, b []string) bool {
		return slices.ContainsFunc(a, func(p string) bool { return slices.Contains(b, p) })
	}
	return common(nx.pools, ny.pools) || (x.HostID == y.HostID && common(nx.networks, ny.networks))
}

// overlap: y was on when x started, or they started at about the same time.
func overlap(x, y HostAlert) bool {
	d := x.Started.Sub(y.Started)
	if d.Abs() <= together {
		return true
	}
	return d > 0 && (y.Resolved == nil || y.Resolved.After(x.Started))
}

// Incidents groups alerts, newest incident first. invs are the hosts' inventories by ID.
func Incidents(list []HostAlert, invs map[string]Inventory, changes []Change, now time.Time) []Incident {
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b HostAlert) int { return a.Started.Compare(b.Started) })
	of := make([]needs, len(list))
	group := make([]int, len(list))
	for i, a := range list {
		of[i], group[i] = a.needs(invs), i
	}
	var find func(int) int
	find = func(i int) int {
		if group[i] != i {
			group[i] = find(group[i])
		}
		return group[i]
	}
	for i := range list {
		for j := range i {
			x, y := i, j
			linked := overlap(list[x], list[y]) && depends(list[x], list[y], of[x], of[y]) > 0 ||
				overlap(list[y], list[x]) && depends(list[y], list[x], of[y], of[x]) > 0 ||
				list[x].Started.Sub(list[y].Started) <= together && alike(list[x], list[y], of[x], of[y])
			if linked {
				group[find(i)] = find(j)
			}
		}
	}
	members := map[int][]int{}
	for i := range list {
		members[find(i)] = append(members[find(i)], i)
	}
	out := make([]Incident, 0, len(members))
	for _, idx := range members {
		out = append(out, incident(list, of, idx, changes, now))
	}
	slices.SortFunc(out, func(a, b Incident) int {
		if (a.Ended == nil) != (b.Ended == nil) {
			if a.Ended == nil {
				return -1
			}
			return 1
		}
		return cmp.Or(b.Started.Compare(a.Started), strings.Compare(a.ID, b.ID))
	})
	return out
}

func incident(list []HostAlert, of []needs, idx []int, changes []Change, now time.Time) Incident {
	slices.Sort(idx) // by start
	root := idx[0]
	for _, i := range idx {
		if rank(list[i].Kind) < rank(list[root].Kind) {
			root = i
		}
	}
	in := Incident{ID: list[root].ID, Root: list[root], Severity: alerts.Warning, Started: list[idx[0]].Started, Changes: []Change{}}
	var end time.Time
	open, explained, sum := false, 0, 0
	for _, i := range idx {
		a := list[i]
		in.Alerts = append(in.Alerts, a)
		if a.Severity == alerts.Critical {
			in.Severity = alerts.Critical
		}
		if a.Resolved == nil {
			open = true
		} else if a.Resolved.After(end) {
			end = *a.Resolved
		}
		if c := depends(a, list[root], of[i], of[root]); c > 0 {
			explained++
			sum += c
		}
	}
	if !open {
		in.Ended = &end
	}
	// Changes to what the incident is about, or to the host as a whole.
	about := func(c Change) bool {
		return c.Machine == "" || slices.ContainsFunc(idx, func(i int) bool { return strings.EqualFold(serverOf(list[i]), c.Machine) })
	}
	in.Changes = Before(slices.DeleteFunc(slices.Clone(changes), func(c Change) bool { return !about(c) }), in.Started, now)

	switch n := len(idx) - 1; {
	case explained > 0:
		in.Confidence = sum / explained
		in.Cause = M("{subject} is the likely cause; {n} other alerts follow from it.", "subject", list[root].Subject, "n", explained)
		if explained == 1 {
			in.Cause = M("{subject} is the likely cause; another alert follows from it.", "subject", list[root].Subject)
		}
	case n > 0:
		in.Confidence = 40
		in.Cause = M("These alerts came together and have something in common, but none of them explains the others.")
	default:
		in.Confidence = 0
		in.Cause = M("A single alert; nothing else happened around it.")
	}
	if explained == 0 && len(in.Changes) > 0 {
		in.Confidence = max(in.Confidence, 45)
		in.Cause = M("Something was changed shortly before it began; look there first.")
	}
	return in
}
