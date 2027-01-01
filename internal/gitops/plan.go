package gitops

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Action is what a step does.
type Action string

const (
	Create  Action = "create"
	Modify  Action = "change"
	Same    Action = "same"
	Blocked Action = "blocked" // cannot be done; the notes say why
	Adopt   Action = "adopt"   // a machine of that name exists that the repository did not make
	Gone    Action = "gone"    // it was made from the repository and is not there any more
	Left    Action = "left"    // its description left the repository; it stays
)

// asks tells whether a person has to agree to the step by name.
func (a Action) asks() bool { return a == Adopt || a == Gone || a == Left }

// Diff is one thing that differs.
type Diff struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// Step is what has to happen to one machine or network.
type Step struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Host    string   `json:"host"`
	UUID    string   `json:"uuid,omitempty"`
	Action  Action   `json:"action"`
	Changes []Diff   `json:"changes"`
	Notes   []string `json:"notes"`
	File    string   `json:"file,omitempty"`
	Line    int      `json:"line,omitempty"`

	hostID string
	fresh  bool
	obj    Object
	calls  []call
}

// Key names a step when a person agrees to it.
func (s Step) Key() string { return s.Kind + " " + s.Name }

// call is one request to VirtoMir's own API.
type call struct {
	say, method, path string
	body              any
}

// Plan is what differs between the files and what is there.
type Plan struct {
	// ID changes with the commit and with every difference: only what somebody saw is applied.
	ID       string   `json:"id"`
	Commit   string   `json:"commit,omitempty"`
	Steps    []Step   `json:"steps"`
	Problems []string `json:"problems"`
}

// Todo are the steps that can be done without asking anybody by name.
func (p Plan) Todo() (n int) {
	for _, s := range p.Steps {
		if s.Action == Create || s.Action == Modify {
			n++
		}
	}
	return n
}

func (p *Plan) seal() {
	var bodies []any
	for _, s := range p.Steps {
		for _, c := range s.calls {
			bodies = append(bodies, c.path, c.body)
		}
	}
	raw, _ := json.Marshal([]any{p.Commit, p.Steps, p.Problems, bodies})
	sum := sha256.Sum256(raw)
	p.ID = hex.EncodeToString(sum[:8])
}

// Owned is a machine a source made or took over.
type Owned struct {
	UUID string `json:"uuid"`
	// Made: what the file said about the parts that count only when a machine is made.
	Made string `json:"made"`
	// Fresh: it was made here and has not got as far as its first start yet.
	Fresh bool `json:"fresh,omitempty"`
}

// world is what is there.
type world struct {
	self     string // this host's ID
	hosts    []worldHost
	machines map[string]machineNow // by UUID, only those a file or an owner names
}

type worldHost struct {
	id, name string
	err      error // it did not answer
	domains  []virt.Domain
	networks []virt.VNetwork
}

type machineNow struct {
	err       error
	settings  virt.Settings
	disk      string // the first disk's device name
	diskBytes uint64
	backups   []schedule.Schedule
	firewall  virt.Firewall
}

func (w world) host(name string) *worldHost {
	for i := range w.hosts {
		if h := &w.hosts[i]; name == "" && h.id == w.self || name != "" && strings.EqualFold(h.name, name) {
			return h
		}
	}
	return nil
}

func (w world) byUUID(uuid string) (*worldHost, *virt.Domain) {
	for i := range w.hosts {
		for j := range w.hosts[i].domains {
			if strings.EqualFold(w.hosts[i].domains[j].UUID, uuid) {
				return &w.hosts[i], &w.hosts[i].domains[j]
			}
		}
	}
	return nil, nil
}

// byName prefers the given host.
func (w world) byName(name string, first *worldHost) (*worldHost, *virt.Domain) {
	order := []*worldHost{first}
	for i := range w.hosts {
		if &w.hosts[i] != first {
			order = append(order, &w.hosts[i])
		}
	}
	for _, h := range order {
		for j := range h.domains {
			if h.domains[j].Name == name {
				return h, &h.domains[j]
			}
		}
	}
	return nil, nil
}

func (w world) silent() (names []string) {
	for _, h := range w.hosts {
		if h.err != nil {
			names = append(names, h.name)
		}
	}
	return names
}

// locate finds the machine a description is about.
func (w world) locate(m *Machine, owned map[string]Owned) (h *worldHost, d *virt.Domain, mine bool) {
	if o, ok := owned[m.Name]; ok {
		if h, d := w.byUUID(o.UUID); d != nil {
			return h, d, true
		}
	}
	at := w.host(m.Host)
	if at == nil {
		return nil, nil, false
	}
	h, d = w.byName(m.Name, at)
	return h, d, false
}

// makePlan compares. direct: the files were handed over by an administrator who looks at the
// plan, so machines that exist need no adoption. others: machines of other sources, name by UUID.
func makePlan(objs []Object, problems []string, w world, owned map[string]Owned, others map[string]string, direct bool) Plan {
	p := Plan{Steps: []Step{}, Problems: append([]string{}, problems...)}
	named := map[string]bool{}
	nets := map[string]bool{} // networks this plan makes, "host/name"
	for _, kind := range []string{"Network", "Machine"} {
		for _, o := range objs {
			if (o.Network != nil) != (kind == "Network") {
				continue
			}
			var s Step
			if o.Network != nil {
				s = networkStep(o.Network, w)
				if s.Action == Create {
					nets[s.hostID+"/"+s.Name] = true
				}
			} else {
				named[o.Machine.Name] = true
				s = machineStep(o.Machine, w, owned, others, direct, nets)
			}
			s.Kind, s.File, s.Line, s.obj = kind, o.File, o.Line, o
			if s.Changes == nil {
				s.Changes = []Diff{}
			}
			if s.Notes == nil {
				s.Notes = []string{}
			}
			p.Steps = append(p.Steps, s)
		}
	}
	if len(problems) == 0 { // a file that cannot be read has not left
		var left []string
		for name := range owned {
			if !named[name] {
				left = append(left, name)
			}
		}
		slices.Sort(left)
		for _, name := range left {
			s := Step{Kind: "Machine", Name: name, UUID: owned[name].UUID, Action: Left, Changes: []Diff{}, Notes: []string{}}
			if h, d := w.byUUID(s.UUID); d != nil {
				s.Host, s.hostID = h.name, h.id
				s.Notes = append(s.Notes, "No file describes it any more. It stays as it is; delete it on its own page if it is not needed")
			} else if quiet := w.silent(); len(quiet) > 0 {
				s.Notes = append(s.Notes, "No file describes it any more. It was not found, but "+strings.Join(quiet, ", ")+" did not answer")
			} else {
				s.Notes = append(s.Notes, "No file describes it any more, and it is not there either")
			}
			p.Steps = append(p.Steps, s)
		}
	}
	p.seal()
	return p
}

func blocked(s Step, f string, a ...any) Step {
	s.Action, s.Changes, s.calls = Blocked, nil, nil
	s.Notes = append(s.Notes, fmt.Sprintf(f, a...))
	return s
}

func networkStep(n *Network, w world) Step {
	s := Step{Name: n.Name, Host: n.Host}
	h := w.host(n.Host)
	if h == nil {
		return blocked(s, "there is no host %s", n.Host)
	}
	s.Host, s.hostID = h.name, h.id
	if h.err != nil {
		return blocked(s, "%s does not answer: %v", h.name, h.err)
	}
	i := slices.IndexFunc(h.networks, func(x virt.VNetwork) bool { return x.Name == n.Name })
	if i < 0 {
		s.Action = Create
		s.Changes = []Diff{{"mode", "", n.Mode}}
		if n.Subnet != "" {
			s.Changes = append(s.Changes, Diff{"subnet", "", n.Subnet})
		}
		if n.Bridge != "" {
			s.Changes = append(s.Changes, Diff{"bridge", "", n.Bridge})
		}
		s.calls = []call{{"Making the network " + n.Name, http.MethodPost, "/api/v1/networks", n.spec()}}
		return s
	}
	now := h.networks[i]
	var diff []Diff
	if now.Mode != n.Mode {
		diff = append(diff, Diff{"mode", now.Mode, n.Mode})
	}
	if n.Subnet != "" && netOf(now.Subnet) != netOf(n.Subnet) {
		diff = append(diff, Diff{"subnet", netOf(now.Subnet), n.Subnet})
	}
	if n.Bridge != "" && now.Bridge != n.Bridge {
		diff = append(diff, Diff{"bridge", now.Bridge, n.Bridge})
	}
	if n.DHCPStart != "" && now.DHCPStart != n.DHCPStart || n.DHCPEnd != "" && now.DHCPEnd != n.DHCPEnd {
		diff = append(diff, Diff{"dhcp", now.DHCPStart + " - " + now.DHCPEnd, n.DHCPStart + " - " + n.DHCPEnd})
	}
	if len(diff) > 0 {
		s = blocked(s, "a network that exists is not changed, machines may hang on it. Change it on the Networks page, or give the file another name")
		s.Changes = diff
		return s
	}
	s.Action = Same
	return s
}

func netOf(s string) string {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked().String()
	}
	return s
}

func machineStep(m *Machine, w world, owned map[string]Owned, others map[string]string, direct bool, nets map[string]bool) Step {
	s := Step{Name: m.Name, Host: m.Host}
	target := w.host(m.Host)
	if target == nil {
		return blocked(s, "there is no host %s", m.Host)
	}
	h, d, mine := w.locate(m, owned)
	if d == nil {
		s.Host, s.hostID = target.name, target.id
		if quiet := w.silent(); len(quiet) > 0 {
			return blocked(s, "it is not on the hosts that answer, but %s did not: it may be there", strings.Join(quiet, ", "))
		}
		if why := m.newProblem(); why != "" {
			return blocked(s, "%s", why)
		}
		s.Action = Create
		if _, was := owned[m.Name]; was {
			s.Action = Gone
			s.Notes = append(s.Notes, "Somebody deleted this machine. Making it again gives an empty new one")
		}
		if m.Bridge == "" && m.Network != "none" {
			n := orStr(m.Network, "default")
			if !nets[target.id+"/"+n] && !slices.ContainsFunc(target.networks, func(x virt.VNetwork) bool { return x.Name == n }) {
				return blocked(s, "%s has no network %s", target.name, n)
			}
		}
		s.Changes = m.summary()
		s.calls = []call{{"Making " + m.Name, http.MethodPost, "/api/v1/domains", struct {
			virt.CreateSpec
			Project string `json:"project,omitempty"`
		}{m.spec(), m.Project}}}
		return s
	}
	s.Host, s.hostID, s.UUID = h.name, h.id, d.UUID
	if by, taken := others[strings.ToLower(d.UUID)]; taken {
		return blocked(s, "the repository %s looks after this machine", by)
	}
	if d.Template || d.Kind == "container" {
		return blocked(s, "there is a template or container of this name")
	}
	now, ok := w.machines[strings.ToLower(d.UUID)]
	if !ok || now.err != nil {
		return blocked(s, "it could not be read: %v", now.err)
	}
	if m.Host != "" && h != target {
		s.Notes = append(s.Notes, "It runs on "+h.name+"; files do not move machines")
	}
	if o := owned[m.Name]; mine && o.Made != m.made() {
		s.Notes = append(s.Notes, "image, iso, os, firmware, pool, network, project and cloudInit count only when a machine is made: their change in the file does nothing here")
	}
	if mine && owned[m.Name].Fresh {
		m, s.fresh = m.started(), true
	}
	s.compare(m, *d, now)
	switch {
	case !mine && !direct:
		s.Action = Adopt
		s.Notes = append(s.Notes, "There is a machine of this name that the repository did not make. It is left alone until you agree to take it over")
	case len(s.calls) > 0:
		s.Action = Modify
	default:
		s.Action = Same
	}
	return s
}

// started is the description with the first start, unless the file says otherwise.
func (m *Machine) started() *Machine {
	c := *m
	if c.Running == nil {
		on := true
		c.Running = &on
	}
	return &c
}

// made is the part of a description that counts only when the machine is made.
func (m *Machine) made() string {
	raw, _ := json.Marshal([]any{m.OS, m.Image, m.ISO, m.Firmware, m.Pool, m.Network, m.Bridge, m.Project, m.CloudInit})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func (m *Machine) summary() []Diff {
	out := []Diff{{"vcpus", "", strconv.Itoa(int(m.VCPUs))}, {"memoryMiB", "", strconv.FormatUint(m.MemoryMiB, 10)}, {"diskGiB", "", strconv.FormatUint(m.DiskGiB, 10)}}
	for _, x := range []Diff{{"image", "", m.Image}, {"iso", "", m.ISO}, {"bridge", "", m.Bridge}} {
		if x.To != "" {
			out = append(out, x)
		}
	}
	if m.Bridge == "" {
		out = append(out, Diff{"network", "", orStr(m.Network, "default")})
	}
	if m.Backup != nil {
		out = append(out, Diff{"backup", "", backupText(m.Backup.schedule())})
	}
	if m.Firewall != nil {
		out = append(out, Diff{"firewall", "", firewallText(m.Firewall.firewall())})
	}
	return append(out, Diff{"running", "", yesNo(m.Running == nil || *m.Running)})
}

func isOn(st virt.DomainState) bool { return st != virt.StateShutoff && st != virt.StateCrashed }

// compare finds what differs and the requests that change it, the start last: a machine never
// runs before its firewall is there.
func (s *Step) compare(m *Machine, d virt.Domain, now machineNow) {
	path := "/api/v1/domains/" + url.PathEscape(d.UUID)
	do := func(say, method, p string, body any) {
		s.calls = append(s.calls, call{m.Name + ": " + say, method, p, body})
	}
	differ := func(field, from, to string) { s.Changes = append(s.Changes, Diff{field, from, to}) }

	set, resized := now.settings, false
	if m.VCPUs != 0 && m.VCPUs != set.VCPUs {
		differ("vcpus", strconv.Itoa(int(set.VCPUs)), strconv.Itoa(int(m.VCPUs)))
		if set.VCPUs = m.VCPUs; m.VCPUs > set.MaxVCPUs {
			set.MaxVCPUs, set.Sockets, set.Cores, set.Threads = m.VCPUs, 1, int(m.VCPUs), 1
		}
		resized = true
	}
	if m.MemoryMiB != 0 && m.MemoryMiB != set.MemoryMiB {
		differ("memoryMiB", strconv.FormatUint(set.MemoryMiB, 10), strconv.FormatUint(m.MemoryMiB, 10))
		set.MemoryMiB, set.CurrentMemoryMiB, resized = m.MemoryMiB, m.MemoryMiB, true
	}
	if m.Description != nil && strings.TrimSpace(*m.Description) != strings.TrimSpace(set.Description) {
		differ("description", set.Description, strings.TrimSpace(*m.Description))
		set.Description = strings.TrimSpace(*m.Description)
		do("saving the description", http.MethodPut, path+"/settings", nil)
	}
	if resized {
		s.calls = nil
		do("setting CPUs and memory", http.MethodPut, path+"/settings", nil)
		if isOn(d.State) {
			s.Notes = append(s.Notes, "What a running machine cannot take counts from its next start")
		}
	}
	if len(s.calls) > 0 {
		s.calls[0].body = set
	}
	if m.DiskGiB != 0 && now.disk != "" && now.diskBytes > 0 {
		switch have := now.diskBytes >> 30; {
		case m.DiskGiB<<30 > now.diskBytes:
			differ("diskGiB", strconv.FormatUint(have, 10), strconv.FormatUint(m.DiskGiB, 10))
			do("growing the disk", http.MethodPost, path+"/disks/"+url.PathEscape(now.disk)+"/resize", map[string]uint64{"sizeGiB": m.DiskGiB})
		case m.DiskGiB < have:
			s.Notes = append(s.Notes, fmt.Sprintf("The disk has %d GiB and is not made smaller: that would destroy data", have))
		}
	}
	if m.Firewall != nil {
		want := m.Firewall.firewall()
		want.ACLs = now.firewall.ACLs // shared rule sets are not the file's
		if normal(want) != normal(now.firewall) {
			from, to := firewallText(now.firewall), firewallText(want)
			if from == to {
				to += " (other rules)"
			}
			differ("firewall", from, to)
			do("setting the firewall", http.MethodPut, path+"/firewall", want)
		}
	}
	if m.Backup != nil {
		want := m.Backup.schedule()
		want.Domain = d.UUID
		switch len(now.backups) {
		case 0:
			differ("backup", "", backupText(want))
			do("planning its backups", http.MethodPut, "/api/v1/schedules", want)
		case 1:
			have := now.backups[0]
			if backupText(have) != backupText(want) {
				want.ID = have.ID
				differ("backup", backupText(have), backupText(want))
				do("changing its backup plan", http.MethodPut, "/api/v1/schedules", want)
			}
		default:
			s.Notes = append(s.Notes, "It has several backup plans; they are left as they are")
		}
	}
	if m.Autostart != nil && *m.Autostart != d.Autostart {
		differ("autostart", yesNo(d.Autostart), yesNo(*m.Autostart))
		do("setting autostart", http.MethodPut, path+"/autostart", map[string]bool{"enabled": *m.Autostart})
	}
	if m.Running != nil && *m.Running != isOn(d.State) {
		differ("running", yesNo(isOn(d.State)), yesNo(*m.Running))
		if *m.Running {
			do("starting it", http.MethodPost, path+"/actions/start", nil)
		} else {
			do("asking it to shut down", http.MethodPost, path+"/actions/shutdown", nil)
		}
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// normal writes a firewall the way two that do the same are equal.
func normal(f virt.Firewall) string {
	if !f.Enabled {
		return "off"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %t", orStr(f.DefaultIn, "accept"), orStr(f.DefaultOut, "accept"), f.AntiSpoof)
	for _, r := range f.Rules {
		remote := netOf(r.Remote)
		if a, err := netip.ParseAddr(r.Remote); err == nil {
			remote = a.String()
		}
		from, to, _ := strings.Cut(strings.ReplaceAll(r.Ports, " ", ""), "-")
		if to == "" {
			to = from
		}
		fmt.Fprintf(&b, "\n%s %s %s %s %s-%s %s", r.Direction, r.Action, r.Protocol, remote, from, to, r.Comment)
	}
	return b.String()
}

func firewallText(f virt.Firewall) string {
	if !f.Enabled {
		return "off"
	}
	rules := "1 rule"
	if n := len(f.Rules); n != 1 {
		rules = fmt.Sprintf("%d rules", n)
	}
	return fmt.Sprintf("in: %s, out: %s, %s", orStr(f.DefaultIn, "accept"), orStr(f.DefaultOut, "accept"), rules)
}

func backupText(s schedule.Schedule) string {
	when := "daily at " + s.At
	switch s.Every {
	case "hours":
		when = fmt.Sprintf("every %d hours", s.Hours)
	case "weekly":
		when = fmt.Sprintf("weekly on day %d at %s", s.Weekday, s.At)
	}
	when += fmt.Sprintf(", keeps %d", s.Keep)
	if s.KeepDaily+s.KeepWeekly+s.KeepMonthly+s.KeepYearly > 0 {
		when += fmt.Sprintf(" (%d daily, %d weekly, %d monthly, %d yearly)", s.KeepDaily, s.KeepWeekly, s.KeepMonthly, s.KeepYearly)
	}
	if s.FullEvery > 1 {
		when += fmt.Sprintf(", a full one every %d", s.FullEvery)
	}
	if !s.Enabled {
		when += ", switched off"
	}
	return when
}
