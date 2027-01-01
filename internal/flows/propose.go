package flows

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sdn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const (
	// manyOutside addresses that use one port are the public: the rule is for everyone.
	manyOutside = 8
	// manyPorts one source tried on a machine is a scan, not something to allow.
	manyPorts = 25
	// firstTemporary is where Linux and Windows take the ports of outgoing connections from.
	firstTemporary = 32768
	// shortWatch is too little to see a nightly backup or a weekly report.
	shortWatch = 7 * 24 * time.Hour
)

// Proposal is a firewall for one machine that lets in what was seen, and nothing else. A
// person looks at it, takes out what does not belong and applies it.
type Proposal struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	// Sentence says it in words.
	Sentence string         `json:"sentence"`
	Rules    []ProposedRule `json:"rules"`
	// Skipped is what was seen and is not proposed, with the reason.
	Skipped  []SkippedFlow `json:"skipped"`
	Warnings []string      `json:"warnings"`
	Since    time.Time     `json:"since,omitzero"`
	// Ports are the machine's adapters on software-defined networks; those take a security
	// group instead of the machine's firewall.
	Ports []sdn.Port `json:"ports,omitempty"`
}

// ProposedRule is a rule with what speaks for it.
type ProposedRule struct {
	virt.FirewallRule
	Source string    `json:"source"` // who it is for, by name
	Conns  int64     `json:"conns"`
	Bytes  int64     `json:"bytes,omitempty"`
	Last   time.Time `json:"last"`
}

// SkippedFlow is a flow the proposal leaves out.
type SkippedFlow struct {
	Flow
	Reason string `json:"reason"`
}

// Propose writes the rules for what others sent to a machine. host are this host's addresses.
func Propose(m Machine, ms []Machine, fs []Flow, fw virt.Firewall, sets map[string][]virt.FirewallRule, host []netip.Addr, now time.Time) Proposal {
	p := Proposal{Machine: m.ID, Name: m.Name, Rules: []ProposedRule{}, Skipped: []SkippedFlow{}, Warnings: []string{}}
	byID := map[string]Machine{}
	for _, x := range ms {
		byID[x.ID] = x
	}
	me := MachineParty(m.ID)
	tried := map[string]map[int]bool{}
	outside := map[string]map[string]bool{} // service → addresses outside
	var in []Flow
	for _, f := range fs {
		if f.To != me {
			continue
		}
		if p.Since.IsZero() || f.First.Before(p.Since) {
			p.Since = f.First
		}
		if tried[f.From] == nil {
			tried[f.From] = map[int]bool{}
		}
		tried[f.From][f.Port] = true
		if !strings.HasPrefix(f.From, kindMachine) && f.From != partyHost {
			s := service(f)
			if outside[s] == nil {
				outside[s] = map[string]bool{}
			}
			outside[s][f.From] = true
		}
		in = append(in, f)
	}
	skip := func(f Flow, why string) { p.Skipped = append(p.Skipped, SkippedFlow{f, why}) }
	add := func(f Flow, remote, source string) {
		r := virt.FirewallRule{Direction: "in", Action: "accept", Protocol: f.Protocol, Remote: remote, Comment: comment("from " + source)}
		if f.Protocol == "tcp" || f.Protocol == "udp" {
			r.Ports = strconv.Itoa(f.Port)
		}
		if i := slices.IndexFunc(p.Rules, func(o ProposedRule) bool { return o.FirewallRule == r }); i >= 0 {
			o := &p.Rules[i]
			o.Conns, o.Bytes = o.Conns+f.Conns, o.Bytes+f.Bytes
			if f.Last.After(o.Last) {
				o.Last = f.Last
			}
			return
		}
		p.Rules = append(p.Rules, ProposedRule{FirewallRule: r, Source: source, Conns: f.Conns, Bytes: f.Bytes, Last: f.Last})
	}
	for _, f := range in {
		switch {
		case len(tried[f.From]) > manyPorts:
			skip(f, fmt.Sprintf("this source tried %d ports: that looks like a scan", len(tried[f.From])))
			continue
		case f.Conns > 0 && f.Unanswered >= f.Conns:
			skip(f, "nobody answered")
			continue
		case f.Protocol != "tcp" && f.Protocol != "udp" && f.Protocol != "icmp":
			skip(f, "a machine's firewall has no rules for protocol "+f.Protocol)
			continue
		case f.Protocol != "icmp" && f.Port == 0:
			skip(f, "the port is not known")
			continue
		case Decide(fw, sets, packetIn(f, byID)).By == "own" && !Decide(fw, sets, packetIn(f, byID)).Allow:
			skip(f, "a rule of this machine blocks it")
			continue
		}
		if f.Protocol != "icmp" && f.Port >= firstTemporary {
			p.warn("Port " + strconv.Itoa(f.Port) + " looks like a temporary one, which changes with every connection: check whether the program can use a fixed port.")
		}
		if id, ok := machineOf(f.From); ok {
			src := byID[id]
			if len(src.Addresses()) == 0 {
				skip(f, "the address of the other machine is not known now")
				continue
			}
			for _, a := range src.Addresses() {
				if reaches(m, a) {
					add(f, a.String(), src.Name)
				}
			}
			continue
		}
		if f.From == partyHost {
			for _, a := range host {
				if a = a.Unmap().WithZone(""); a.IsValid() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && reaches(m, a) {
					add(f, a.String(), "this host")
				}
			}
			continue
		}
		a, ok := addressOf(f.From)
		if n := outside[service(f)]; !ok || len(n) > manyOutside || n[partyOutside] {
			add(f, "", "anyone")
			continue
		}
		add(f, a.String(), a.String())
	}
	if len(p.Rules) == 0 {
		p.Sentence = "Nothing was seen that " + m.Name + " answers, so there is nothing to propose yet."
		return p
	}
	slices.SortStableFunc(p.Rules, func(a, b ProposedRule) int {
		return cmp.Or(cmp.Compare(b.Conns, a.Conns), strings.Compare(a.Remote, b.Remote), strings.Compare(a.Ports, b.Ports))
	})
	p.Sentence = sentence(m.Name, p.Rules)
	if now.Sub(p.Since) < shortWatch {
		p.warn("Only " + spanText(now.Sub(p.Since)) + " were watched: something that runs once a week or a month is not in this list.")
	}
	return p
}

func (p *Proposal) warn(s string) {
	if !slices.Contains(p.Warnings, s) {
		p.Warnings = append(p.Warnings, s)
	}
}

func service(f Flow) string { return f.Protocol + "/" + strconv.Itoa(f.Port) }

// reaches: the machine has an address of the same family; without any known, both count.
func reaches(m Machine, a netip.Addr) bool {
	as := m.Addresses()
	return len(as) == 0 || slices.ContainsFunc(as, func(x netip.Addr) bool { return x.Is4() == a.Is4() })
}

func spanText(d time.Duration) string {
	switch h := int(d.Hours()); {
	case h < 1:
		return "a few minutes"
	case h < 48:
		return strconv.Itoa(h) + " hours"
	default:
		return strconv.Itoa(h/24) + " days"
	}
}

func comment(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '"' || r < ' ' {
			return -1
		}
		return r
	}, s)
	return strings.ToValidUTF8(s[:min(len(s), 100)], "")
}

func portText(r virt.FirewallRule) string {
	if r.Ports == "" {
		return r.Protocol
	}
	return r.Protocol + " " + r.Ports
}

// sentence: "db is reached by web on tcp 5432: allow this and block the rest."
func sentence(name string, rs []ProposedRule) string {
	var order []string
	ports := map[string][]string{}
	for _, r := range rs {
		if ports[r.Source] == nil {
			order = append(order, r.Source)
		}
		if t := portText(r.FirewallRule); !slices.Contains(ports[r.Source], t) {
			ports[r.Source] = append(ports[r.Source], t)
		}
	}
	const most = 4
	var parts []string
	for _, s := range order[:min(len(order), most)] {
		parts = append(parts, s+" on "+strings.Join(ports[s], ", "))
	}
	text := strings.Join(parts, "; ")
	if n := len(order) - most; n > 0 {
		text += fmt.Sprintf("; and %d more", n)
	}
	return name + " is reached only by " + text + ": allow this and block the rest."
}

// Firewall is the machine's firewall with rules in force; its own rules stay and come first.
func Firewall(fw virt.Firewall, rules []virt.FirewallRule) (virt.Firewall, error) {
	for _, r := range rules {
		if r.Direction != "in" || r.Action != "accept" {
			return fw, invalidf("a proposal only lets something in")
		}
	}
	if err := virt.CheckRules(rules); err != nil {
		return fw, err
	}
	if !fw.Enabled {
		fw.Rules, fw.ACLs, fw.DefaultOut, fw.AntiSpoof = nil, nil, "accept", false
	}
	fw.Rules = slices.Clone(fw.Rules)
	for _, r := range append(slices.Clone(rules), dhcpRule) {
		if !slices.ContainsFunc(fw.Rules, func(o virt.FirewallRule) bool { o.Comment, r.Comment = "", ""; return o == r }) {
			fw.Rules = append(fw.Rules, r)
		}
	}
	fw.Enabled, fw.DefaultIn = true, "drop"
	return fw, nil
}

// Group is a security group with the same rules, for a port of a software-defined network.
// Its machines may still connect out.
func Group(name, vpc string, rules []virt.FirewallRule) (sdn.SecurityGroup, error) {
	g := sdn.SecurityGroup{VPCID: vpc, Name: name, Description: "Made by the Traffic page from observed connections.", DefaultDeny: true,
		Rules: []sdn.SecurityRule{{Direction: "egress", Action: "allow-related", Priority: 100, Protocol: "any", Description: "machines may connect out"}}}
	if err := virt.CheckRules(rules); err != nil {
		return g, err
	}
	for _, r := range rules {
		if r.Direction != "in" || r.Action != "accept" {
			return g, invalidf("a proposal only lets something in")
		}
		x := sdn.SecurityRule{Direction: "ingress", Action: "allow-related", Priority: 1000, Protocol: r.Protocol, Description: r.Comment}
		if x.Protocol == "all" {
			x.Protocol = "any"
		}
		if r.Ports != "" {
			x.PortMin, x.PortMax, _ = portsOf(r.Ports)
		}
		if n, ok := prefixOf(r.Remote); ok {
			x.RemoteCIDR = n.String()
		}
		g.Rules = append(g.Rules, x)
	}
	return g, nil
}

// ProposeSegment writes what a tag's machines are reached by, sources by their tags where
// they have one. It is a draft that watches first.
func ProposeSegment(t Tag, tags []Tag, ms []Machine, fs []Flow, fws map[string]virt.Firewall, sets map[string][]virt.FirewallRule, host []netip.Addr, now time.Time) (Segment, []SkippedFlow, []string) {
	s := Segment{Tag: t.ID, Allow: []Allow{}, Mode: Watching, Ping: true}
	var skipped []SkippedFlow
	var warnings []string
	byAddr := map[string]Machine{}
	for _, m := range ms {
		for _, a := range m.Addresses() {
			byAddr[a.String()] = m
		}
	}
	for _, m := range withTag(t, ms) {
		if m.Host != "" {
			continue
		}
		p := Propose(m, ms, fs, fws[m.ID], sets, host, now)
		skipped = append(skipped, p.Skipped...)
		for _, w := range p.Warnings {
			if !slices.Contains(warnings, w) {
				warnings = append(warnings, w)
			}
		}
		for _, r := range p.Rules {
			if r.Protocol == "icmp" {
				continue // Ping covers it
			}
			a := Allow{From: r.Remote, Protocol: r.Protocol, Ports: r.Ports}
			if a.From == "" {
				a.From = "any"
			} else if src, ok := byAddr[r.Remote]; ok {
				if g := smallestTag(src, tags, ms); g != "" {
					a.From = "tag:" + g
				} else {
					a.Comment = comment(src.Name)
				}
			}
			if !slices.Contains(s.Allow, a) {
				s.Allow = append(s.Allow, a)
			}
		}
	}
	return s, skipped, warnings
}

func smallestTag(m Machine, tags []Tag, ms []Machine) string {
	best, size := "", 0
	for _, t := range tags {
		if n := len(withTag(t, ms)); t.Has(m) && (best == "" || n < size) {
			best, size = t.ID, n
		}
	}
	return best
}
