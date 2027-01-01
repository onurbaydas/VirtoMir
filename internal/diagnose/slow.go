package diagnose

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// Answer is the reply to "why is it slow?".
type Answer struct {
	// State: "found" (Causes is not empty, the likeliest first), "nothing" or "off" (the
	// machine does not run, so there is nothing to measure).
	State  string    `json:"state"`
	Causes []Finding `json:"causes"`
	// Hints are settings that cost speed but are not what makes it slow now.
	Hints []Finding `json:"hints"`
	// Since is when it began to be slower than usual, and Changes what was done shortly before.
	Since   *time.Time `json:"since,omitempty"`
	Changes []Change   `json:"changes"`
	// Looked names what was looked at, so "nothing found" can be judged.
	Looked []Evidence `json:"looked"`
	// Missing says what could not be measured.
	Missing []Msg     `json:"missing"`
	Time    time.Time `json:"time"`
}

// Finding is one cause with its remedy.
type Finding struct {
	Code       string     `json:"code"`
	Area       string     `json:"area"`       // cpu, memory, disk, network, job, change, state
	Confidence int        `json:"confidence"` // percent
	Cause      Msg        `json:"cause"`
	Remedy     Msg        `json:"remedy"`
	Evidence   []Evidence `json:"evidence"`
	Action     *Action    `json:"action,omitempty"`
}

// Evidence is one measured fact.
type Evidence struct {
	What  Msg    `json:"what"`
	Value string `json:"value"`
}

// Action is a way to carry out the remedy with a call that exists anyway.
type Action struct {
	// Kind: "call" (Method, Path, Body), "settings" (Set changes fields of the machine's
	// settings, which are saved the usual way) or "link" (Href, a page of the panel).
	Kind   string         `json:"kind"`
	Label  Msg            `json:"label"`
	Role   string         `json:"role,omitempty"` // the role the call needs
	Method string         `json:"method,omitempty"`
	Path   string         `json:"path,omitempty"`
	Body   any            `json:"body,omitempty"`
	Set    map[string]any `json:"set,omitempty"`
	Href   string         `json:"href,omitempty"`
}

// Change is something that was changed.
type Change struct {
	Time    time.Time `json:"time"`
	User    string    `json:"user,omitempty"`
	Machine string    `json:"machine,omitempty"` // UUID, when it was about one
	// Method and Path are the request, as the activity log has it; Outside: the definition was
	// changed without VirtoMir.
	Method  string `json:"method,omitempty"`
	Path    string `json:"path,omitempty"`
	Outside bool   `json:"outside,omitempty"`
}

// Job is long work that runs now.
type Job struct{ Kind, Title string }

// Peer is another machine of the same host.
type Peer struct {
	UUID, Name string
	VCPUs      int
	Load       Load
	Config     Config
}

// Host is what the rules look at of the host.
type Host struct {
	CPUs   int
	VCPUs  int // of all running machines
	Load   HostLoad
	Pools  []Pool
	Jobs   []Job
	Sample Sample
}

// Subject is a machine with everything around it.
type Subject struct {
	UUID, Name string
	State      string
	Why        string // why it is paused, as libvirt says
	Config     Config
	Load       Load
	// Snapshots counts those that made an extra disk layer.
	Snapshots   int
	UsualCPU    Usual
	UsualDisk   Usual
	Host        Host
	Peers       []Peer
	Changes     []Change // newest first
	NamePeers   bool     // the caller may see the other machines
	HistoryLess bool     // there is no metric history
}

// Thresholds. A cause below sure is only a hint.
const (
	sure        = 50
	slowDiskMs  = 20.0 // an ordinary request on an SSD takes well below 2 ms, on a disk below 15
	busyPct     = 90.0
	nearLimit   = 0.9
	waitingPct  = 10.0
	changeAhead = 2 * time.Hour
)

func pct(v float64) string { return fmt.Sprintf("%.0f %%", v) }
func ms(v float64) string  { return fmt.Sprintf("%.1f ms", v) }
func bps(v float64) string { return Bytes(v) + "/s" }

func ev(text string, v string, kv ...any) Evidence { return Evidence{M(text, kv...), v} }

func link(href, label string) *Action { return &Action{Kind: "link", Label: M(label), Href: href} }

func (s Subject) page(tab string) string { return "/machines/" + url.PathEscape(s.UUID) + tab }

func (s Subject) peerName(p Peer) string {
	if s.NamePeers {
		return p.Name
	}
	return "—"
}

func (s Subject) call(method, rest string, body any, label string, kv ...any) *Action {
	return &Action{Kind: "call", Label: M(label, kv...), Role: "admin", Method: method, Path: "/api/v1/domains/" + url.PathEscape(s.UUID) + rest, Body: body}
}

// ForMachine says why a machine is slow.
func ForMachine(s Subject, now time.Time) Answer {
	a := Answer{State: "nothing", Causes: []Finding{}, Hints: []Finding{}, Changes: []Change{}, Missing: []Msg{}, Time: now, Looked: []Evidence{}}
	if s.State != "running" && s.State != "blocked" {
		a.State = "off"
		if s.State == "paused" {
			a.State = "found"
			a.Causes = append(a.Causes, s.paused())
		}
		return a
	}
	var all []Finding
	for _, rule := range []func() []Finding{s.emulated, s.processor, s.memory, s.disks, s.network, s.work} {
		all = append(all, rule()...)
	}
	a.when(s.Changes, now, s.UsualCPU, s.UsualDisk)
	if len(a.Changes) > 0 && !slices.ContainsFunc(all, func(f Finding) bool { return f.Confidence >= sure }) {
		c := a.Changes[0]
		all = append(all, Finding{Code: "change-before", Area: "change", Confidence: 55,
			Cause:    M("It became busier than usual shortly after something was changed."),
			Remedy:   M("Look at that change in the machine's history; an earlier definition can be restored there."),
			Evidence: []Evidence{ev("Changed", c.Time.UTC().Format(time.RFC3339)), ev("Unusual since", a.Since.UTC().Format(time.RFC3339))},
			Action:   link(s.page("#changes"), "Open the change history")})
	}
	a.sort(all)

	l := s.Load
	a.Looked = append(a.Looked, ev("Processor use of the machine", pct(l.CPU)))
	if s.Host.Sample.Known {
		a.Looked = append(a.Looked, ev("Time its vCPUs waited for a processor", pct(s.Host.Sample.Waiting)))
	} else {
		a.Missing = append(a.Missing, M("How long its vCPUs waited for a processor could not be read."))
	}
	if l.GuestOf > 0 {
		a.Looked = append(a.Looked, ev("Memory in use in the guest", pct(float64(l.GuestUsed)*100/float64(l.GuestOf))))
	} else {
		a.Missing = append(a.Missing, M("The guest does not report its memory use (it needs the balloon driver)."))
	}
	for _, k := range sortedKeys(l.Disks) {
		a.Looked = append(a.Looked, ev("Answer time of disk {disk}", ms(l.Disks[k].LatencyMs), "disk", k))
	}
	a.Looked = append(a.Looked, ev("Processor use of the host", pct(s.Host.Load.CPU)), ev("Memory in use on the host", pct(s.Host.Load.Mem())))
	if l.Samples < 10 {
		a.Missing = append(a.Missing, M("There are only a few seconds of measurements yet; look again in a minute."))
	}
	if s.HistoryLess {
		a.Missing = append(a.Missing, M("There is no metric history, so nothing can be said about what is usual."))
	}
	return a
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// sort puts the likeliest cause first and what is only a hint apart.
func (a *Answer) sort(all []Finding) {
	slices.SortStableFunc(all, func(x, y Finding) int { return cmp.Compare(y.Confidence, x.Confidence) })
	for _, f := range all {
		if f.Confidence >= sure {
			a.Causes = append(a.Causes, f)
		} else {
			a.Hints = append(a.Hints, f)
		}
	}
	if len(a.Causes) > 0 {
		a.State = "found"
	}
}

// when finds since when it is unusual and what was changed shortly before.
func (a *Answer) when(changes []Change, now time.Time, usual ...Usual) {
	var since time.Time
	for _, u := range usual {
		if !u.Since.IsZero() && (since.IsZero() || u.Since.Before(since)) {
			since = u.Since
		}
	}
	if since.IsZero() {
		return
	}
	a.Since = &since
	a.Changes = append(a.Changes, Before(changes, since, now)...)
}

// Before picks the changes of the two hours before since (a minute of slack: samples and the
// log are not to the second), newest first, at most five.
func Before(changes []Change, since, now time.Time) []Change {
	out := []Change{}
	for _, c := range changes {
		if c.Time.After(since.Add(time.Minute)) || c.Time.Before(since.Add(-changeAhead)) || c.Time.After(now) {
			continue
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(x, y Change) int { return y.Time.Compare(x.Time) })
	return out[:min(len(out), 5)]
}

func (s Subject) paused() Finding {
	f := Finding{Code: "paused", Area: "state", Confidence: 99, Evidence: []Evidence{ev("State", s.State)},
		Cause: M("The machine is paused, so nothing in it runs."), Remedy: M("Resume it."),
		Action: &Action{Kind: "call", Label: M("Resume"), Role: "operator", Method: "POST", Path: "/api/v1/domains/" + url.PathEscape(s.UUID) + "/actions/resume"}}
	full := s.fullPool()
	if s.Why == "ioerror" || full != "" {
		f.Code, f.Area, f.Action = "paused-storage", "disk", link("/storage", "Open storage")
		f.Cause = M("The machine was stopped by an error of its storage: a write to its disk failed.")
		f.Remedy = M("Make the storage work again or free space on it, then resume the machine.")
		if full != "" {
			f.Evidence = append(f.Evidence, ev("Full storage pool", full))
		}
	}
	return f
}

func (s Subject) fullPool() string {
	for _, d := range s.Config.Disks {
		if p, ok := poolNamed(s.Host.Pools, d.PoolOf(s.Host.Pools)); ok && !d.CDROM && usedPct(p) >= 99 {
			return p.Name
		}
	}
	return ""
}

func poolNamed(pools []Pool, name string) (Pool, bool) {
	return Inventory{Pools: pools}.PoolByName(name)
}

func usedPct(p Pool) float64 {
	if !p.Fills || !p.Active || p.CapacityBytes == 0 {
		return 0
	}
	return max(100-float64(p.FreeBytes)*100/float64(p.CapacityBytes), p.ThinData, p.ThinMeta)
}

func (s Subject) emulated() []Finding {
	if s.Config.KVM {
		return nil
	}
	return []Finding{{Code: "no-kvm", Area: "cpu", Confidence: 96,
		Cause:    M("The machine runs without hardware virtualisation: every instruction is emulated."),
		Remedy:   M("Switch on VT-x or AMD-V in the host's firmware, then set the machine's type to kvm."),
		Evidence: []Evidence{ev("Virtualisation", "qemu (TCG)")}, Action: link(s.page("#xml"), "Open the definition")}}
}

func (s Subject) processor() []Finding {
	var out []Finding
	c, l, h := s.Config, s.Load, s.Host
	if c.CPULimit > 0 && l.CPU >= nearLimit*float64(c.CPULimit) {
		return []Finding{{Code: "cpu-limit", Area: "cpu", Confidence: 93,
			Cause:    M("The machine has reached its own processor limit of {limit} %.", "limit", c.CPULimit),
			Remedy:   M("Raise or remove its processor limit."),
			Evidence: []Evidence{ev("Processor use of the machine", pct(l.CPU)), ev("Its limit", pct(float64(c.CPULimit)))},
			Action:   &Action{Kind: "settings", Label: M("Remove the limit"), Role: "admin", Set: map[string]any{"cpuLimit": 0}}}}
	}
	waits := h.Sample.Known && h.Sample.Waiting >= waitingPct
	over := []Evidence{ev("Processor use of the host", pct(h.Load.CPU)), ev("vCPUs given to running machines", fmt.Sprintf("%d : %d", h.VCPUs, h.CPUs))}
	if h.Sample.Known {
		over = append([]Evidence{ev("Time its vCPUs waited for a processor", pct(h.Sample.Waiting))}, over...)
	}
	if peer, cpus := s.pinnedTogether(); peer != nil && (waits || (l.CPU >= 50 && peer.Load.CPU >= 50)) {
		conf := 72
		if waits {
			conf = 91
		}
		out = append(out, Finding{Code: "pinning", Area: "cpu", Confidence: conf,
			Cause:    M("It is pinned to the same processors as {name}, and both want them at once.", "name", s.peerName(*peer)),
			Remedy:   M("Pin the two machines to different processors, or remove the pinning."),
			Evidence: append([]Evidence{ev("Shared processors", cpus)}, over...), Action: link(s.page("#settings"), "Open the settings")})
	} else if waits {
		f := Finding{Code: "cpu-wait", Area: "cpu", Confidence: int(min(65+h.Sample.Waiting, 95)), Evidence: over,
			Cause:  M("The host has too few processors for all of its machines: this one waits {pct} % of the time for one.", "pct", h.Sample.Waiting),
			Remedy: M("Move a machine to another host, or give the busiest ones fewer vCPUs."), Action: link("/machines", "Open the machines")}
		if p := s.busiest(); p != nil {
			f.Evidence = append(f.Evidence, ev("Busiest other machine", s.peerName(*p)+" "+pct(p.Load.CPU)))
		}
		out = append(out, f)
	} else if !h.Sample.Known && h.Load.CPU >= busyPct {
		out = append(out, Finding{Code: "host-cpu", Area: "cpu", Confidence: 70, Evidence: over,
			Cause:  M("The processors of the host are busy: {pct} %.", "pct", h.Load.CPU),
			Remedy: M("Move a machine to another host, or give the busiest ones fewer vCPUs."), Action: link("/machines", "Open the machines")})
	}
	if waits {
		return out // it wants more than it gets; its own size is not the point
	}
	if l.CPU >= busyPct {
		f := Finding{Code: "cpu-full", Area: "cpu", Confidence: 82,
			Cause:    M("The machine uses all of its {n} vCPUs.", "n", c.VCPUs),
			Remedy:   M("Give it more vCPUs, or find the program in it that uses them."),
			Evidence: []Evidence{ev("Processor use of the machine", pct(l.CPU)), ev("Processor use of the host", pct(h.Load.CPU))}, Action: link(s.page("#settings"), "Open the settings")}
		if s.UsualCPU.Median > 0 {
			f.Evidence = append(f.Evidence, ev("Usual over the last day", pct(s.UsualCPU.Median)))
		}
		if c.VCPUs >= h.CPUs && h.CPUs > 0 {
			f.Remedy = M("It already has as many vCPUs as the host has processors: find the program in it that uses them, or move it to a bigger host.")
		} else if h.Load.CPU < 60 && c.VCPUs < c.MaxVCPUs {
			f.Action = &Action{Kind: "settings", Label: M("Give it {n} vCPUs", "n", c.MaxVCPUs), Role: "admin", Set: map[string]any{"vcpus": c.MaxVCPUs}}
		}
		out = append(out, f)
	} else if len(l.VCPU) > 1 && slices.Max(l.VCPU) >= 95 {
		out = append(out, Finding{Code: "one-thread", Area: "cpu", Confidence: 62,
			Cause:    M("One of its vCPUs is fully busy while the others are not: a program in it uses only one."),
			Remedy:   M("More vCPUs do not help; a faster processor or a program that uses several does."),
			Evidence: []Evidence{ev("Busiest vCPU", pct(slices.Max(l.VCPU))), ev("Processor use of the machine", pct(l.CPU))}})
	}
	return out
}

// pinnedTogether finds a running machine pinned to a processor this one is pinned to as well.
func (s Subject) pinnedTogether() (*Peer, string) {
	mine := map[int]bool{}
	for _, set := range s.Config.Pinning {
		for c := range CPUSet(set) {
			mine[c] = true
		}
	}
	if len(mine) == 0 {
		return nil, ""
	}
	var worst *Peer
	var shared []int
	for i, p := range s.Peers {
		var both []int
		for _, set := range p.Config.Pinning {
			for c := range CPUSet(set) {
				if mine[c] && !slices.Contains(both, c) {
					both = append(both, c)
				}
			}
		}
		if len(both) > 0 && (worst == nil || p.Load.CPU > worst.Load.CPU) {
			worst, shared = &s.Peers[i], both
		}
	}
	slices.Sort(shared)
	return worst, strings.Trim(strings.ReplaceAll(fmt.Sprint(shared), " ", ", "), "[]")
}

func (s Subject) busiest() *Peer {
	var best *Peer
	for i, p := range s.Peers {
		if best == nil || p.Load.CPU*float64(p.VCPUs) > best.Load.CPU*float64(best.VCPUs) {
			best = &s.Peers[i]
		}
	}
	return best
}

func (s Subject) memory() []Finding {
	var out []Finding
	c, l, h := s.Config, s.Load, s.Host
	if sw := h.Sample.SwappedKiB; sw > 0 && c.CurKiB > 0 {
		share := float64(sw) * 100 / float64(c.CurKiB)
		moving := h.Sample.SwapIn+h.Sample.SwapOut >= 50
		conf := 40
		if share >= 3 {
			conf = 66
		}
		if moving && share >= 1 {
			conf = 90
		}
		out = append(out, Finding{Code: "host-swap", Area: "memory", Confidence: conf,
			Cause:    M("The host has moved {size} of this machine's memory to its swap, which is as slow as a disk.", "size", Bytes(float64(sw)*1024)),
			Remedy:   M("Free memory on the host: stop or move a machine, or give some less memory."),
			Evidence: []Evidence{ev("In the host's swap", Bytes(float64(sw)*1024)), ev("Memory in use on the host", pct(h.Load.Mem())), ev("Pages swapped per second", fmt.Sprintf("%.0f", h.Sample.SwapIn+h.Sample.SwapOut))}, Action: link("/machines", "Open the machines")})
	}
	if l.GuestOf == 0 {
		return out
	}
	used := float64(l.GuestUsed) * 100 / float64(l.GuestOf)
	if used < 92 {
		return out
	}
	es := []Evidence{ev("Memory in use in the guest", pct(used)), ev("It has now", Bytes(float64(c.CurKiB)*1024)), ev("It may have", Bytes(float64(c.MemKiB)*1024))}
	if c.Balloon && c.CurKiB < c.MemKiB*9/10 {
		f := Finding{Code: "balloon", Area: "memory", Confidence: 89, Evidence: es,
			Cause:  M("The balloon took memory away from the machine: it has {now} of {all}, and that is full.", "now", Bytes(float64(c.CurKiB)*1024), "all", Bytes(float64(c.MemKiB)*1024)),
			Remedy: M("Give it all of its memory back.")}
		free := uint64(0)
		if h.Load.MemKiB > h.Load.UsedKiB {
			free = h.Load.MemKiB - h.Load.UsedKiB
		}
		if free > (c.MemKiB-c.CurKiB)+h.Load.MemKiB/20 { // and 5 % stay free for the host
			f.Action = &Action{Kind: "settings", Label: M("Give the memory back"), Role: "admin", Set: map[string]any{"currentMemoryMiB": c.MemKiB >> 10}}
		} else {
			f.Remedy = M("Give it all of its memory back; the host needs free memory for that first.")
		}
		return append(out, f)
	}
	return append(out, Finding{Code: "memory-full", Area: "memory", Confidence: 78, Evidence: es,
		Cause:  M("The memory of the machine is full ({pct} %), so it has no room to cache and may swap.", "pct", used),
		Remedy: M("Give it more memory, or find the program in it that uses it."), Action: link(s.page("#settings"), "Open the settings")})
}

func (s Subject) disks() []Finding {
	var out []Finding
	for _, d := range s.Config.Disks {
		if d.CDROM {
			continue
		}
		l := s.Load.Disks[d.Target]
		pool, _ := poolNamed(s.Host.Pools, d.PoolOf(s.Host.Pools))
		if f, ok := s.limited(d, l); ok {
			out = append(out, f)
			continue // the rest follows from it
		}
		if u := usedPct(pool); u >= 95 {
			conf := 58
			if u >= 99 {
				conf = 88
			}
			out = append(out, Finding{Code: "pool-full", Area: "disk", Confidence: conf,
				Cause:    M("The storage pool {pool} is almost full ({pct} %): writing gets slow and then fails.", "pool", pool.Name, "pct", u),
				Remedy:   M("Free space in the pool or make it bigger."),
				Evidence: []Evidence{ev("Used in {pool}", pct(u), "pool", pool.Name), ev("Free", Bytes(float64(pool.FreeBytes)))},
				Action:   link("/storage#"+url.PathEscape(pool.Name), "Open the pool")})
		}
		out = append(out, s.slowDisk(d, l, pool)...)
	}
	return out
}

// limited: the disk does as much as its own limit lets it.
func (s Subject) limited(d DiskConfig, l DiskLoad) (Finding, bool) {
	t := d.Tune
	if t == nil {
		return Finding{}, false
	}
	worst, used, limit := 0.0, "", ""
	at := func(now float64, max uint64, show func(float64) string) {
		if max > 0 && now/float64(max) > worst {
			worst, used, limit = now/float64(max), show(now), show(float64(max))
		}
	}
	iops := func(v float64) string { return fmt.Sprintf("%.0f IOPS", v) }
	at(l.bps(), t.TotalBytesSec, bps)
	at(l.ReadBps, t.ReadBytesSec, bps)
	at(l.WriteBps, t.WriteBytesSec, bps)
	at(l.iops(), t.TotalIopsSec, iops)
	at(l.ReadIOPS, t.ReadIopsSec, iops)
	at(l.WriteIOPS, t.WriteIopsSec, iops)
	if worst < nearLimit {
		return Finding{}, false
	}
	return Finding{Code: "disk-limit", Area: "disk", Confidence: 94,
		Cause:    M("Disk {disk} has reached its own I/O limit of {limit}.", "disk", d.Target, "limit", limit),
		Remedy:   M("Raise the limit of the disk, if the storage has room for it."),
		Evidence: []Evidence{ev("Disk {disk} now", used, "disk", d.Target), ev("Its limit", limit), ev("Answer time of disk {disk}", ms(l.LatencyMs), "disk", d.Target)},
		Action:   s.call("PUT", "/disks/"+url.PathEscape(d.Target)+"/qos", twice(*t), "Double the limit")}, true
}

func twice(t virt.DiskIoTune) virt.DiskIoTune {
	return virt.DiskIoTune{TotalBytesSec: 2 * t.TotalBytesSec, ReadBytesSec: 2 * t.ReadBytesSec, WriteBytesSec: 2 * t.WriteBytesSec,
		TotalIopsSec: 2 * t.TotalIopsSec, ReadIopsSec: 2 * t.ReadIopsSec, WriteIopsSec: 2 * t.WriteIopsSec,
		TotalIopsSecMax: 2 * t.TotalIopsSecMax, TotalBytesSecMax: 2 * t.TotalBytesSecMax}
}

// slowDisk explains a disk that answers slowly; without that, its settings are only hints.
func (s Subject) slowDisk(d DiskConfig, l DiskLoad, pool Pool) []Finding {
	slow := l.LatencyMs >= slowDiskMs && l.iops() >= 2
	es := []Evidence{ev("Answer time of disk {disk}", ms(l.LatencyMs), "disk", d.Target), ev("Disk {disk} now", fmt.Sprintf("%.0f IOPS, %s", l.iops(), bps(l.bps())), "disk", d.Target)}
	if s.UsualDisk.Median > 0 {
		es = append(es, ev("Usual over the last day", ms(s.UsualDisk.Median)))
	}
	if s.Host.Sample.StallIO > 0 {
		es = append(es, ev("Time the host stalled on disks", pct(s.Host.Sample.StallIO)))
	}
	var out []Finding
	add := func(code string, whenSlow int, cause, remedy Msg, act *Action, more ...Evidence) {
		conf := whenSlow
		if !slow {
			conf = 30
		}
		out = append(out, Finding{Code: code, Area: "disk", Confidence: conf, Cause: cause, Remedy: remedy, Evidence: append(slices.Clone(es), more...), Action: act})
	}
	if slow {
		if n, share := s.noisy(pool.Name, l); n != nil {
			act := (*Action)(nil)
			if s.NamePeers {
				act = link("/machines/"+url.PathEscape(n.UUID), "Open that machine")
			}
			add("noisy-neighbour", 86, M("{name} keeps the storage busy that this machine shares with it.", "name", s.peerName(*n)),
				M("Give its disk an I/O limit, or move one of the two to other storage."), act, ev("Its share of the pool's traffic", pct(share*100)))
		}
	}
	switch d.Cache {
	case "writethrough", "directsync":
		add("disk-cache", 74, M("Disk {disk} waits for every write to reach the storage (cache mode {mode}).", "disk", d.Target, "mode", d.Cache),
			M("Use the cache mode none, which is as safe with a guest that flushes, as every current one does."), link(s.page("#hardware"), "Open the hardware"))
	}
	switch d.Bus {
	case "ide", "sata", "usb":
		add("disk-bus", 71, M("Disk {disk} is on an emulated {bus} controller, which is much slower than VirtIO.", "disk", d.Target, "bus", strings.ToUpper(d.Bus)),
			M("Install the VirtIO drivers in the guest, then connect the disk by VirtIO."), link(s.page("#hardware"), "Open the hardware"))
	}
	if d.Chain >= 4 {
		add("snapshot-chain", 70, M("Disk {disk} is read through {n} layers of snapshots.", "disk", d.Target, "n", d.Chain),
			M("Delete snapshots that are no longer needed; that joins the layers."), link(s.page("#snapshots"), "Open the snapshots"))
	}
	if slow && !slices.ContainsFunc(out, func(f Finding) bool { return f.Confidence >= 70 }) {
		cause := M("The storage behind disk {disk} answers slowly: {ms} ms for each request.", "disk", d.Target, "ms", l.LatencyMs)
		if pool.Name != "" {
			cause = M("The storage pool {pool} answers slowly: {ms} ms for each request of disk {disk}.", "pool", pool.Name, "disk", d.Target, "ms", l.LatencyMs)
		}
		add("disk-slow", 68, cause, M("Look at the health of the disks behind it, or move the disk to faster storage."), link("/storage", "Open storage"))
	}
	return out
}

// noisy finds another machine that makes most of a pool's traffic.
func (s Subject) noisy(pool string, mine DiskLoad) (*Peer, float64) {
	if pool == "" {
		return nil, 0
	}
	total, most := mine.bps(), 0.0
	var worst *Peer
	for i, p := range s.Peers {
		sum, iops := 0.0, 0.0
		for _, d := range p.Config.Disks {
			if d.PoolOf(s.Host.Pools) == pool {
				sum += p.Load.Disks[d.Target].bps()
				iops += p.Load.Disks[d.Target].iops()
			}
		}
		total += sum
		if sum > most && (sum >= 20<<20 || iops >= 500) {
			worst, most = &s.Peers[i], sum
		}
	}
	if worst == nil || most < total/2 {
		return nil, 0
	}
	return worst, most / total
}

func (s Subject) network() []Finding {
	var out []Finding
	const mbit = 1e6 / 8
	for _, n := range s.Config.NICs {
		l := s.Load.NICs[n.Dev]
		rx, tx := l.RxBps/mbit, l.TxBps/mbit
		show := func(v float64) string { return fmt.Sprintf("%.0f Mbit/s", v) }
		if (n.InMbps > 0 && rx >= nearLimit*float64(n.InMbps)) || (n.OutMbps > 0 && tx >= nearLimit*float64(n.OutMbps)) {
			out = append(out, Finding{Code: "nic-limit", Area: "network", Confidence: 91,
				Cause:    M("Its network adapter has reached its own limit."),
				Remedy:   M("Raise the limit of the adapter."),
				Evidence: []Evidence{ev("Into the machine", show(rx)+" / "+limitOf(n.InMbps)), ev("Out of the machine", show(tx)+" / "+limitOf(n.OutMbps))},
				Action:   s.call("PUT", "/interfaces/"+url.PathEscape(n.MAC)+"/bandwidth", virt.NICBandwidth{InMbps: 2 * n.InMbps, OutMbps: 2 * n.OutMbps}, "Double the limit")})
			continue
		}
		if strings.HasPrefix(n.Model, "e1000") || n.Model == "rtl8139" || n.Model == "pcnet" {
			conf := 30
			if rx+tx >= 300 {
				conf = 67
			}
			out = append(out, Finding{Code: "nic-model", Area: "network", Confidence: conf,
				Cause:    M("Its network adapter is an emulated {model}, which is much slower than VirtIO.", "model", n.Model),
				Remedy:   M("Install the VirtIO drivers in the guest, then change the adapter's model to VirtIO."),
				Evidence: []Evidence{ev("Traffic", show(rx+tx))}, Action: link(s.page("#hardware"), "Open the hardware")})
		}
		if l.Problems >= 10 {
			out = append(out, Finding{Code: "nic-drops", Area: "network", Confidence: 60,
				Cause:    M("Its network adapter loses {n} packets a second.", "n", l.Problems),
				Remedy:   M("The guest does not take packets fast enough: give it more vCPUs, or an adapter with several queues."),
				Evidence: []Evidence{ev("Lost packets per second", fmt.Sprintf("%.0f", l.Problems)), ev("Traffic", show(rx+tx))}, Action: link(s.page("#hardware"), "Open the hardware")})
		}
	}
	return append(out, s.Host.uplink()...)
}

func limitOf(mbps uint) string {
	if mbps == 0 {
		return "∞"
	}
	return fmt.Sprintf("%d Mbit/s", mbps)
}

func (h Host) uplink() []Finding {
	var out []Finding
	for _, l := range h.Sample.Links {
		if now := max(l.RxBps, l.TxBps) * 8 / 1e6; now >= nearLimit*l.Mbps {
			out = append(out, Finding{Code: "link-full", Area: "network", Confidence: 80,
				Cause:    M("The network link {link} of the host is full.", "link", l.Name),
				Remedy:   M("Limit the machine that sends the most, move big copies to the night, or add a faster link."),
				Evidence: []Evidence{ev("Traffic", fmt.Sprintf("%.0f Mbit/s", now)), ev("Speed of the link", fmt.Sprintf("%.0f Mbit/s", l.Mbps))}, Action: link("/networks", "Open the networks")})
		}
	}
	return out
}

// heavy are the jobs that read or write whole disks.
var heavy = []string{"backup", "restore", "restore-test", "snapshot", "clone", "move", "migrate", "disk-move", "import", "export", "copy", "offsite", "verify", "template", "deploy", "disk-sparsify"}

func (h Host) heavyJobs() []string {
	var out []string
	for _, j := range h.Jobs {
		if slices.Contains(heavy, j.Kind) {
			out = append(out, j.Title)
		}
	}
	return out
}

// work: a backup, a migration or another big copy runs on the host.
func (s Subject) work() []Finding {
	titles := s.Host.heavyJobs()
	if len(titles) == 0 {
		return nil
	}
	conf := 38
	for _, d := range s.Load.Disks {
		if d.LatencyMs >= slowDiskMs {
			conf = 79
		}
	}
	if slices.ContainsFunc(titles, func(t string) bool { return mentions(t, s.Name) }) {
		conf = max(conf, 60)
	}
	if !s.NamePeers {
		titles = nil
	}
	return []Finding{{Code: "job", Area: "job", Confidence: conf,
		Cause:    M("A big copy runs on the host right now, and it uses the same disks."),
		Remedy:   M("Wait until it is done; move it to a quieter hour if it happens often."),
		Evidence: []Evidence{ev("Running now", strings.Join(titles, ", "))}, Action: link("/activity", "Open the activity")}}
}

// mentions reports whether a title names the machine as a whole word.
func mentions(title, name string) bool {
	return name != "" && slices.Contains(strings.Fields(title), name)
}

// ForHost says why a host is slow.
func ForHost(h Host, machines []Peer, changes []Change, usual Usual, now time.Time) Answer {
	a := Answer{State: "nothing", Causes: []Finding{}, Hints: []Finding{}, Changes: []Change{}, Missing: []Msg{}, Time: now}
	var all []Finding
	var top *Peer
	for i, p := range machines {
		if top == nil || p.Load.CPU*float64(p.VCPUs) > top.Load.CPU*float64(top.VCPUs) {
			top = &machines[i]
		}
	}
	if h.Load.CPU >= 85 {
		f := Finding{Code: "host-cpu", Area: "cpu", Confidence: 88, Cause: M("The processors of the host are busy: {pct} %.", "pct", h.Load.CPU),
			Remedy:   M("Move a machine to another host, or give the busiest ones fewer vCPUs."),
			Evidence: []Evidence{ev("vCPUs given to running machines", fmt.Sprintf("%d : %d", h.VCPUs, h.CPUs))}, Action: link("/machines", "Open the machines")}
		if top != nil && h.CPUs > 0 {
			share := top.Load.CPU * float64(top.VCPUs) / float64(h.CPUs)
			f.Evidence = append(f.Evidence, ev("Busiest machine", top.Name+" "+pct(share)))
			if share >= h.Load.CPU/2 {
				f.Code, f.Confidence = "noisy-cpu", 90
				f.Cause = M("{name} alone uses {pct} % of the host's processors.", "name", top.Name, "pct", share)
				f.Remedy = M("Look at why it is busy, give it a processor limit, or move it to another host.")
				f.Action = link("/machines/"+url.PathEscape(top.UUID), "Open that machine")
			}
		}
		all = append(all, f)
	}
	if swap := h.Sample.SwapIn + h.Sample.SwapOut; h.Load.Mem() >= 90 || swap >= 50 {
		conf := 72
		if swap >= 50 {
			conf = 91
		}
		all = append(all, Finding{Code: "host-memory", Area: "memory", Confidence: conf,
			Cause:    M("The memory of the host is running out ({pct} % in use).", "pct", h.Load.Mem()),
			Remedy:   M("Free memory on the host: stop or move a machine, or give some less memory."),
			Evidence: []Evidence{ev("Pages swapped per second", fmt.Sprintf("%.0f", swap)), ev("Time the host stalled on memory", pct(h.Sample.StallMemory))}, Action: link("/machines", "Open the machines")})
	}
	for _, p := range h.Pools {
		if u := usedPct(p); u >= 95 {
			all = append(all, Finding{Code: "pool-full", Area: "disk", Confidence: int(min(u-5, 92)),
				Cause:    M("The storage pool {pool} is almost full ({pct} %): writing gets slow and then fails.", "pool", p.Name, "pct", u),
				Remedy:   M("Free space in the pool or make it bigger."),
				Evidence: []Evidence{ev("Free", Bytes(float64(p.FreeBytes)))}, Action: link("/storage#"+url.PathEscape(p.Name), "Open the pool")})
		}
	}
	if h.Sample.StallIO >= 20 {
		f := Finding{Code: "host-disk", Area: "disk", Confidence: int(min(60+h.Sample.StallIO/2, 88)),
			Cause:    M("The disks of the host cannot keep up: work waited for them {pct} % of the time.", "pct", h.Sample.StallIO),
			Remedy:   M("Give the machine that reads and writes the most an I/O limit, or move it to other storage."),
			Evidence: []Evidence{ev("Disk traffic of the host", bps(h.Load.DiskBps))}, Action: link("/storage", "Open storage")}
		most := 0.0
		for _, p := range machines {
			sum := 0.0
			for _, d := range p.Load.Disks {
				sum += d.bps()
			}
			if sum > most && sum >= 1<<20 {
				most, f.Action = sum, link("/machines/"+url.PathEscape(p.UUID), "Open that machine")
				f.Evidence = append(f.Evidence[:1], ev("Most traffic", p.Name+" "+bps(sum)))
			}
		}
		all = append(all, f)
	}
	all = append(all, h.uplink()...)
	if titles := h.heavyJobs(); len(titles) > 0 {
		conf := 40
		if h.Sample.StallIO >= 10 || h.Load.CPU >= 80 {
			conf = 75
		}
		all = append(all, Finding{Code: "job", Area: "job", Confidence: conf, Cause: M("A big copy runs on the host right now, and it uses the same disks."),
			Remedy: M("Wait until it is done; move it to a quieter hour if it happens often."), Evidence: []Evidence{ev("Running now", strings.Join(titles, ", "))}, Action: link("/activity", "Open the activity")})
	}
	a.when(changes, now, usual)
	a.sort(all)
	a.Looked = []Evidence{ev("Processor use of the host", pct(h.Load.CPU)), ev("Memory in use on the host", pct(h.Load.Mem())),
		ev("Time the host stalled on disks", pct(h.Sample.StallIO)), ev("vCPUs given to running machines", fmt.Sprintf("%d : %d", h.VCPUs, h.CPUs))}
	if h.Load.Samples < 10 {
		a.Missing = append(a.Missing, M("There are only a few seconds of measurements yet; look again in a minute."))
	}
	return a
}
