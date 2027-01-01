package flows

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/netfwd"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// "Why does this packet not get through?" walks through what VirtoMir knows, in the order the
// packet meets it, and names the first thing that stops it. Nothing is sent or changed.

// Question is a connection somebody expects to work.
type Question struct {
	// From and To are a machine's UUID, "outside", "host" or an address.
	From     string `json:"from"`
	To       string `json:"to"`
	Protocol string `json:"protocol"` // tcp, udp, icmp
	Port     int    `json:"port"`
}

func (q Question) validate() error {
	switch {
	case q.Protocol != "tcp" && q.Protocol != "udp" && q.Protocol != "icmp":
		return invalidf("the protocol is tcp, udp or icmp")
	case q.Protocol == "icmp" && q.Port != 0:
		return invalidf("icmp has no ports")
	case q.Protocol != "icmp" && (q.Port < 1 || q.Port > 65535):
		return invalidf("the port is 1 to 65535")
	case q.From == q.To:
		return invalidf("choose two different ends")
	}
	return nil
}

// Facts are what is known about the two ends and what lies between.
type Facts struct {
	Machines  []Machine
	Networks  []netfwd.Net
	Firewalls map[string]virt.Firewall
	Sets      map[string][]virt.FirewallRule
	SetNames  map[string]string
	Forwards  []netfwd.View
	// Host and Guest are the firewalls inside this host and inside the target machine; nil
	// when they cannot be read, with the reason.
	Host, Guest       *admin.Firewall
	HostWhy, GuestWhy string
	// Seen is the same connection as it was last seen.
	Seen *Flow
	Now  time.Time
}

// Step is one thing the packet passes.
type Step struct {
	What  string `json:"what"`
	State string `json:"state"` // ok, blocked, unknown
	Text  string `json:"text"`
}

// Answer names what stops the packet.
type Answer struct {
	Verdict string `json:"verdict"` // blocked, open, unknown
	// Sentence is the reason, Fix what to do about it.
	Sentence string `json:"sentence"`
	Fix      string `json:"fix,omitempty"`
	Steps    []Step `json:"steps"`
}

type end struct {
	name    string
	machine *Machine
	addrs   []netip.Addr
}

func (f Facts) end(s string) (end, error) {
	switch s {
	case "outside":
		return end{name: "a computer outside"}, nil
	case "host":
		return end{name: "this host"}, nil
	}
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		for i, m := range f.Machines {
			if slices.Contains(m.Addresses(), a) {
				return end{m.Name, &f.Machines[i], []netip.Addr{a}}, nil
			}
		}
		return end{name: a.String(), addrs: []netip.Addr{a}}, nil
	}
	for i, m := range f.Machines {
		if m.ID == s {
			return end{m.Name, &f.Machines[i], m.Addresses()}, nil
		}
	}
	return end{}, invalidf("%q is no machine, address, \"host\" or \"outside\"", s)
}

// Explain answers a question from the facts.
func Explain(q Question, f Facts) (Answer, error) {
	a := Answer{Verdict: "open", Steps: []Step{}}
	if err := q.validate(); err != nil {
		return a, err
	}
	from, err := f.end(q.From)
	if err != nil {
		return a, err
	}
	to, err := f.end(q.To)
	if err != nil {
		return a, err
	}
	ok := func(what, text string) { a.Steps = append(a.Steps, Step{what, "ok", text}) }
	unknown := func(what, text string) { a.Steps = append(a.Steps, Step{what, "unknown", text}) }
	blocked := func(what, text, fix string) {
		a.Steps = append(a.Steps, Step{what, "blocked", text})
		if a.Verdict != "blocked" {
			a.Verdict, a.Sentence, a.Fix = "blocked", text, fix
		}
	}
	service := q.Protocol
	if q.Port != 0 {
		service = fmt.Sprintf("%s %d", q.Protocol, q.Port)
	}

	for _, e := range []end{to, from} {
		if m := e.machine; m != nil {
			switch {
			case !m.On:
				blocked("Machine", e.name+" is off.", "Start "+e.name+".")
			case len(m.NICs) == 0:
				blocked("Machine", e.name+" has no network adapter.", "Add a network adapter to "+e.name+".")
			case len(e.addrs) == 0:
				blocked("Machine", e.name+" has no address that this host knows of.", "Look in its console whether it asks for an address (DHCP), or install the guest agent so that a fixed address is known.")
			default:
				ok("Machine", e.name+" runs and has the address "+e.addrs[0].String()+".")
			}
		}
	}

	f.way(q, service, from, to, ok, blocked, unknown)

	remote := func(e end) []netip.Addr { return e.addrs }
	if m := from.machine; m != nil {
		f.rules(from.name, m, Packet{"out", q.Protocol, q.Port, remote(to)}, service, "leave", ok, blocked, unknown)
	}
	if m := to.machine; m != nil {
		f.rules(to.name, m, Packet{"in", q.Protocol, q.Port, remote(from)}, service, "reach", ok, blocked, unknown)
	}

	if to.name == "this host" {
		inside("Host firewall", "this host", f.Host, f.HostWhy, q, from.addrs, ok, blocked, unknown)
	} else if f.Host != nil && dropsForwarded(f.Host.Raw) {
		unknown("Host firewall", "This host has a rule set that drops forwarded packets unless a rule allows them (Docker sets this up); it can stop traffic between networks and on bridges.")
	}
	if m := to.machine; m != nil && m.On {
		inside("Firewall in the machine", to.name, f.Guest, f.GuestWhy, q, from.addrs, ok, blocked, unknown)
	}

	if s := f.Seen; s != nil {
		ago := f.Now.Sub(s.Last).Round(time.Minute).String()
		if s.Conns > 0 && s.Unanswered >= s.Conns {
			unknown("Seen", "This was tried "+ago+" ago and nobody answered.")
		} else {
			ok("Seen", "This connection was answered "+ago+" ago.")
		}
	}
	if a.Verdict == "blocked" {
		return a, nil
	}
	if slices.ContainsFunc(a.Steps, func(s Step) bool { return s.State == "unknown" }) {
		a.Verdict = "unknown"
		a.Sentence = "Nothing that VirtoMir can see stops " + service + " from " + from.name + " to " + to.name + ", but some parts could not be checked."
	} else {
		a.Sentence = "Nothing stops " + service + " from " + from.name + " to " + to.name + "."
	}
	if to.machine != nil && q.Port != 0 {
		a.Fix = "If it still fails, check in " + to.name + " that a program listens on " + service + " and not only on 127.0.0.1."
	}
	return a, nil
}

func (f Facts) net(name, bridge string) *netfwd.Net {
	for i, n := range f.Networks {
		if name != "" && n.Name == name || name == "" && bridge != "" && n.Bridge == bridge {
			return &f.Networks[i]
		}
	}
	return nil
}

// way checks that the two ends are connected at all.
func (f Facts) way(q Question, service string, from, to end, ok func(string, string), blocked func(string, string, string), unknown func(string, string)) {
	if to.machine == nil || len(to.machine.NICs) == 0 {
		if from.machine != nil && to.name != "this host" {
			for _, n := range from.machine.NICs {
				if x := f.net(n.Network, n.Bridge); x != nil && x.Mode != "isolated" && x.Active {
					ok("Network", from.name+" gets out through "+x.Name+".")
					return
				}
			}
			if len(from.machine.NICs) > 0 && f.net(from.machine.NICs[0].Network, "") != nil {
				blocked("Network", from.name+" is only on networks that are isolated or stopped.", "Give "+from.name+" an adapter on a NAT, routed or bridged network.")
			}
		}
		return
	}
	stopped := ""
	for _, n := range to.machine.NICs {
		x := f.net(n.Network, n.Bridge)
		if x != nil && !x.Active {
			stopped = x.Name
			continue
		}
		if from.machine != nil {
			if slices.ContainsFunc(from.machine.NICs, func(o NIC) bool {
				return n.Network != "" && o.Network == n.Network && from.machine.Host == to.machine.Host || n.Bridge != "" && o.Bridge == n.Bridge && from.machine.Host == to.machine.Host
			}) {
				ok("Network", from.name+" and "+to.name+" are on the same network.")
				return
			}
		}
	}
	if stopped != "" && len(to.machine.NICs) == 1 {
		blocked("Network", "The network "+stopped+" is stopped.", "Start the network "+stopped+".")
		return
	}
	if from.name == "this host" {
		ok("Network", "This host reaches the networks of its machines itself.")
		return
	}
	behind := ""
	for _, n := range to.machine.NICs {
		x := f.net(n.Network, n.Bridge)
		if x == nil {
			continue
		}
		switch x.Mode {
		case "nat":
			behind = x.Name
		case "isolated":
		default:
			unknown("Network", to.name+" is on "+x.Name+", which other networks reach through a router; its routes are not known here.")
			return
		}
	}
	if behind == "" {
		if slices.ContainsFunc(to.machine.NICs, func(n NIC) bool { return f.net(n.Network, n.Bridge) == nil }) {
			unknown("Network", "How "+to.name+" is connected is not known here.")
			return
		}
		blocked("Network", to.name+" is only on an isolated network that "+from.name+" is not on.", "Put both on the same network.")
		return
	}
	for _, v := range f.Forwards {
		if v.Machine != to.machine.ID || v.Protocol != q.Protocol {
			continue
		}
		a, b, err := netfwd.Ports(v.HostPort)
		if err != nil || !(q.Port == v.Port || v.Port == 0 && q.Port >= a && q.Port <= b) {
			continue
		}
		if v.Problem != "" {
			blocked("Port forward", "The port forward "+v.HostPort+" to "+to.name+" does not work: "+v.Problem, "Correct the port forward on the Networks page.")
			return
		}
		if len(v.From) > 0 && !slices.ContainsFunc(v.From, func(s string) bool {
			n, ok := prefixOf(s)
			return ok && slices.ContainsFunc(from.addrs, n.Contains)
		}) {
			if len(from.addrs) == 0 {
				unknown("Port forward", "The port forward "+v.HostPort+" lets only "+strings.Join(v.From, ", ")+" in.")
				return
			}
			blocked("Port forward", "The port forward "+v.HostPort+" to "+to.name+" lets only "+strings.Join(v.From, ", ")+" in.", "Add "+from.addrs[0].String()+" to the port forward on the Networks page.")
			return
		}
		ok("Port forward", "Port "+v.HostPort+" of this host goes to "+to.name+", "+service+". Connect to this host, not to the machine's own address.")
		return
	}
	fix := "Add a port forward for " + service + " on the Networks page and connect to this host."
	if q.Port == 0 {
		fix = "Give " + to.name + " an adapter on a bridged network."
	} else if from.machine != nil {
		fix = "Put both on the same network, or add a port forward for " + service + " on the Networks page."
	}
	blocked("Network", to.name+" is behind the NAT network "+behind+", and no port forward leads to "+service+".", fix)
}

func (f Facts) rules(name string, m *Machine, p Packet, service, verb string, ok func(string, string), blocked func(string, string, string), unknown func(string, string)) {
	const what = "Machine firewall"
	if m.Host != "" {
		unknown(what, name+" runs on "+m.Host+"; ask there for its firewall.")
		return
	}
	fw, known := f.Firewalls[m.ID]
	if !known {
		unknown(what, "The firewall of "+name+" could not be read.")
		return
	}
	r := Decide(fw, f.Sets, p)
	set := f.SetNames[r.Set]
	if set == "" {
		set = r.Set
	}
	where := "Open " + name + ", Advanced, Firewall, and "
	switch {
	case r.Allow && r.By == "off":
		ok(what, name+" has no firewall switched on.")
	case r.Allow:
		ok(what, "The firewall of "+name+" lets "+service+" through.")
	case r.By == "own":
		blocked(what, fmt.Sprintf("Rule %d of the firewall of %s blocks %s.", r.N, name, service), where+fmt.Sprintf("change rule %d or put one that allows it before it.", r.N))
	case r.By == "set":
		blocked(what, fmt.Sprintf("Rule %d of the shared rule set %s, which %s follows, blocks %s.", r.N, set, name, service), "Change the rule set "+set+" on the Networks page.")
	default:
		for _, id := range fw.ACLs {
			if strings.HasPrefix(id, "seg-") {
				blocked(what, "The segment that protects "+name+" does not allow "+service+" from there.", "Add it to the segment on the Traffic page.")
				return
			}
		}
		blocked(what, "The firewall of "+name+" lets nothing "+verb+" it that no rule allows, and no rule allows "+service+".", where+"add a rule that allows "+service+".")
	}
}

// inside reads a firewall kept by the operating system of the target.
func inside(what, name string, fw *admin.Firewall, why string, q Question, from []netip.Addr, ok func(string, string), blocked func(string, string, string), unknown func(string, string)) {
	switch {
	case fw == nil:
		if why == "" {
			why = "it was not asked for"
		}
		unknown(what, "The firewall inside "+name+" is not known: "+why+".")
		return
	case !fw.Active:
		ok(what, "No firewall is active inside "+name+".")
		return
	case fw.Tool == "nftables" || q.Protocol == "icmp":
		unknown(what, "Inside "+name+" a firewall ("+fw.Tool+") is active whose rules are not taken apart here.")
		return
	}
	named := []string{}
	for _, r := range fw.Rules {
		switch {
		case r.Text != "" || r.Name != "" && r.Port == "":
			named = append(named, strings.TrimSpace(r.Name+" "+r.Text))
			continue
		case r.Proto != "" && r.Proto != q.Protocol:
			continue
		}
		if r.Port != "" {
			if a, b, valid := portsOf(r.Port); !valid || q.Port < a || q.Port > b {
				continue
			}
		}
		if n, valid := prefixOf(r.Source); r.Source != "" && (!valid || !slices.ContainsFunc(from, n.Contains)) {
			continue
		}
		if r.Allow {
			ok(what, "The firewall inside "+name+" lets it in.")
		} else {
			blocked(what, fmt.Sprintf("The firewall inside %s (%s) blocks %s %d.", name, fw.Tool, q.Protocol, q.Port), "Remove that rule under Servers, "+name+", Firewall.")
		}
		return
	}
	switch {
	case fw.Default == "allow":
		ok(what, "The firewall inside "+name+" lets in what no rule names.")
	case len(named) > 0:
		unknown(what, fmt.Sprintf("The firewall inside %s (%s) has no rule for port %d; it could belong to one of its services: %s.", name, fw.Tool, q.Port, strings.Join(named[:min(len(named), 6)], ", ")))
	default:
		blocked(what, fmt.Sprintf("The firewall inside %s (%s) does not let %s %d in.", name, fw.Tool, q.Protocol, q.Port), "Allow the port under Servers, "+name+", Firewall.")
	}
}

// dropsForwarded: a chain that forwarded packets pass drops by default.
func dropsForwarded(rules string) bool {
	for l := range strings.Lines(rules) {
		if strings.Contains(l, "hook forward") && strings.Contains(l, "policy drop") || strings.HasPrefix(l, ":FORWARD DROP") {
			return true
		}
	}
	return false
}
