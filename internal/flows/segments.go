package flows

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// A tag groups machines: named one by one, or by themselves through a profile, a project or
// the beginning of their name, so a new machine has it without anybody doing anything. A
// segment protects the machines of a tag: only what it lists reaches them.

// Tag is a group of machines.
type Tag struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Machines []string `json:"machines"`
	Profiles []string `json:"profiles,omitempty"`
	Projects []string `json:"projects,omitempty"`
	// Prefix gives the tag to every machine whose name begins with it.
	Prefix string `json:"prefix,omitempty"`
}

// Key and Label make a tag an item of a list.
func (t Tag) Key() string   { return t.ID }
func (t Tag) Label() string { return t.Name }

// tagID leaves room for "seg-" and the host's mark in a rule set's ID of 40 characters.
var tagID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,29}$`)

var prefixRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,59}$`)

func (t *Tag) validate() error {
	t.Name, t.Prefix = strings.TrimSpace(t.Name), strings.TrimSpace(t.Prefix)
	switch {
	case !tagID.MatchString(t.ID):
		return invalidf("a tag's ID is 1 to 30 lower-case letters, digits and dashes")
	case t.Name == "" || len(t.Name) > 60 || strings.ContainsAny(t.Name, "\"\n\r"):
		return invalidf("a tag needs a name of at most 60 characters without quotes")
	case t.Prefix != "" && (len(t.Prefix) < 2 || !prefixRE.MatchString(t.Prefix)):
		return invalidf("the beginning of a name is 2 to 60 letters, digits, dots, dashes and underscores")
	case len(t.Machines) > 1000 || len(t.Profiles) > 100 || len(t.Projects) > 100:
		return invalidf("that are too many entries for one tag")
	}
	if t.Machines == nil {
		t.Machines = []string{}
	}
	return nil
}

// Has tells whether a machine has the tag.
func (t Tag) Has(m Machine) bool {
	return slices.Contains(t.Machines, m.ID) || m.Project != "" && slices.Contains(t.Projects, m.Project) ||
		t.Prefix != "" && strings.HasPrefix(strings.ToLower(m.Name), strings.ToLower(t.Prefix)) ||
		slices.ContainsFunc(m.Profiles, func(p string) bool { return slices.Contains(t.Profiles, p) })
}

func withTag(t Tag, ms []Machine) []Machine {
	var out []Machine
	for _, m := range ms {
		if t.Has(m) {
			out = append(out, m)
		}
	}
	return out
}

// Allow lets something reach the machines of a segment.
type Allow struct {
	// From is "tag:<id>", "any", or an address or network.
	From     string `json:"from"`
	Protocol string `json:"protocol"` // tcp, udp, icmp, all
	Ports    string `json:"ports,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

// Modes of a segment.
const (
	Watching  = "watch"
	Enforcing = "enforce"
)

// Segment protects the machines of a tag.
type Segment struct {
	Tag   string  `json:"tag"`
	Allow []Allow `json:"allow"`
	Mode  string  `json:"mode"`
	// Ping lets pings and the network's error messages in from everywhere.
	Ping bool `json:"ping"`
	// Since is when it began to watch.
	Since   time.Time `json:"since"`
	Updated time.Time `json:"updated"`
}

func (s *Segment) validate(tags []Tag) error {
	has := func(id string) bool { return slices.ContainsFunc(tags, func(t Tag) bool { return t.ID == id }) }
	if !has(s.Tag) {
		return invalidf("there is no tag %q", s.Tag)
	}
	if len(s.Allow) > 100 {
		return invalidf("a segment has at most 100 entries")
	}
	if s.Allow == nil {
		s.Allow = []Allow{}
	}
	for i, a := range s.Allow {
		if id, ok := strings.CutPrefix(a.From, "tag:"); ok {
			if !has(id) {
				return invalidf("entry %d: there is no tag %q", i+1, id)
			}
			a.From = "" // the rest is checked as a rule for everyone
		} else if a.From == "any" {
			a.From = ""
		} else if n, ok := prefixOf(a.From); !ok {
			return invalidf("entry %d: say who may connect: a tag, anyone, or an address or network", i+1)
		} else {
			s.Allow[i].From = textOf(n)
		}
		if err := virt.CheckRules([]virt.FirewallRule{a.rule(a.From)}); err != nil {
			return invalidf("entry %d: %v", i+1, err)
		}
	}
	return nil
}

func textOf(n netip.Prefix) string {
	if n.IsSingleIP() {
		return n.Addr().String()
	}
	return n.String()
}

func (a Allow) rule(remote string) virt.FirewallRule {
	return virt.FirewallRule{Direction: "in", Action: "accept", Protocol: a.Protocol, Remote: remote, Ports: a.Ports, Comment: a.Comment}
}

// SetID is the shared rule set a segment becomes. mark tells the hosts of a cluster apart,
// which all keep the same list of sets.
func SetID(tag, mark string) string { return "seg-" + tag + "-" + mark }

// Compile writes a segment as a shared rule set: one rule per address that may connect.
// waiting names the machines that may connect but have no known address yet.
func Compile(s Segment, tags []Tag, ms []Machine, mark string) (set netacl.ACL, waiting []string, err error) {
	name := s.Tag
	if i := slices.IndexFunc(tags, func(t Tag) bool { return t.ID == s.Tag }); i >= 0 {
		name = tags[i].Name
	}
	set = netacl.ACL{ID: SetID(s.Tag, mark), Name: "Segment " + name, Description: "Kept by the Traffic page; change it there."}
	add := func(r virt.FirewallRule) {
		if !slices.Contains(set.Rules, r) {
			set.Rules = append(set.Rules, r)
		}
	}
	add(dhcpRule)
	if s.Ping {
		add(pingRule)
	}
	for _, a := range s.Allow {
		id, isTag := strings.CutPrefix(a.From, "tag:")
		switch {
		case a.From == "any":
			add(a.rule(""))
		case !isTag:
			add(a.rule(a.From))
		default:
			i := slices.IndexFunc(tags, func(t Tag) bool { return t.ID == id })
			if i < 0 {
				continue
			}
			var from []netip.Addr
			for _, m := range withTag(tags[i], ms) {
				as := m.Addresses()
				if len(as) == 0 && !slices.Contains(waiting, m.Name) {
					waiting = append(waiting, m.Name)
				}
				from = append(from, as...)
			}
			slices.SortFunc(from, netip.Addr.Compare) // the same machines give the same set
			for _, x := range from {
				r := a.rule(x.String())
				if r.Comment == "" {
					r.Comment = "tag " + tags[i].Name
				}
				add(r)
			}
		}
	}
	slices.Sort(waiting)
	if err := set.Validate(); err != nil {
		if len(set.Rules) > 250 {
			return set, waiting, invalidf("this segment needs %d rules, one per address that may connect, and a machine's firewall takes 250: allow a network instead of a tag", len(set.Rules))
		}
		return set, waiting, err
	}
	return set, waiting, nil
}

// protected is a machine's firewall with a segment's set in force.
func protected(fw virt.Firewall, set string) virt.Firewall {
	fw.ACLs = slices.Clone(fw.ACLs)
	if !fw.Enabled { // rules written down but switched off stay off
		fw = virt.Firewall{DefaultIn: "accept", DefaultOut: "accept", Rules: []virt.FirewallRule{}, Adapters: fw.Adapters, Unsupported: fw.Unsupported}
	}
	fw.Enabled, fw.DefaultIn = true, "drop"
	if !slices.Contains(fw.ACLs, set) {
		fw.ACLs = append(fw.ACLs, set)
	}
	return fw
}

func isProtected(fw virt.Firewall, set string) bool {
	return fw.Enabled && fw.DefaultIn == "drop" && slices.Contains(fw.ACLs, set)
}

// Blocked is traffic a segment would not have let through.
type Blocked struct {
	Flow
	// Own: a rule of the machine itself blocks it, with or without the segment.
	Own bool `json:"own,omitempty"`
}

// WouldBlock lists what a segment in force would have blocked of the flows.
func WouldBlock(s Segment, tags []Tag, ms []Machine, fws map[string]virt.Firewall, sets map[string][]virt.FirewallRule, fs []Flow, mark string) ([]Blocked, error) {
	set, _, err := Compile(s, tags, ms, mark)
	if err != nil {
		return nil, err
	}
	all := map[string][]virt.FirewallRule{}
	for id, rs := range sets {
		all[id] = rs
	}
	all[set.ID] = set.Rules
	byID := map[string]Machine{}
	for _, m := range ms {
		byID[m.ID] = m
	}
	i := slices.IndexFunc(tags, func(t Tag) bool { return t.ID == s.Tag })
	if i < 0 {
		return nil, invalidf("there is no tag %q", s.Tag)
	}
	out := []Blocked{}
	for _, f := range fs {
		id, ok := machineOf(f.To)
		m, known := byID[id]
		if !ok || !known || m.Host != "" || !tags[i].Has(m) {
			continue
		}
		if r := Decide(protected(fws[id], set.ID), all, packetIn(f, byID)); !r.Allow {
			out = append(out, Blocked{Flow: f, Own: r.By == "own"})
		}
	}
	return out, nil
}

func packetIn(f Flow, byID map[string]Machine) Packet {
	p := Packet{Direction: "in", Protocol: f.Protocol, Port: f.Port}
	if id, ok := machineOf(f.From); ok {
		p.Remote = byID[id].Addresses()
	} else if a, ok := addressOf(f.From); ok {
		p.Remote = []netip.Addr{a}
	}
	return p
}
