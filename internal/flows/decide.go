package flows

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// Packet is a new connection as the machine's firewall sees it.
type Packet struct {
	Direction string // in, out
	Protocol  string
	Port      int
	// Remote are the addresses the other end may have; empty: not known, so only a rule for
	// everyone fits.
	Remote []netip.Addr
}

// Ruling is what a machine's firewall does with a packet, and which rule says so.
type Ruling struct {
	Allow bool `json:"allow"`
	// By: off (no firewall), own (a rule of the machine), set (a shared rule set), default.
	By   string             `json:"by"`
	N    int                `json:"n,omitempty"`   // the rule's number, from 1
	Set  string             `json:"set,omitempty"` // the shared rule set's ID
	Rule *virt.FirewallRule `json:"rule,omitempty"`
}

func portsOf(s string) (from, to int, ok bool) {
	a, b, isRange := strings.Cut(s, "-")
	from, err := strconv.Atoi(strings.TrimSpace(a))
	to = from
	if err == nil && isRange {
		to, err = strconv.Atoi(strings.TrimSpace(b))
	}
	return from, to, err == nil && from >= 1 && to <= 65535 && from <= to
}

func prefixOf(s string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(a, a.BitLen()), true
}

func fits(r virt.FirewallRule, p Packet) bool {
	if r.Direction != p.Direction || r.Protocol != "all" && r.Protocol != p.Protocol {
		return false
	}
	if r.Ports != "" {
		from, to, ok := portsOf(r.Ports)
		if !ok || p.Port < from || p.Port > to {
			return false
		}
	}
	if r.Remote == "" {
		return true
	}
	n, ok := prefixOf(r.Remote)
	if !ok {
		return false
	}
	for _, a := range p.Remote {
		if n.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

// Decide walks a machine's firewall the way libvirt orders it: the machine's own rules, what
// any of its shared sets blocks, what any of them allows, and last the default.
func Decide(fw virt.Firewall, sets map[string][]virt.FirewallRule, p Packet) Ruling {
	if !fw.Enabled {
		return Ruling{Allow: true, By: "off"}
	}
	for i, r := range fw.Rules {
		if fits(r, p) {
			return Ruling{Allow: r.Action == "accept", By: "own", N: i + 1, Rule: &r}
		}
	}
	for _, blocks := range []bool{true, false} {
		for _, id := range fw.ACLs {
			for i, r := range sets[id] {
				if (r.Action != "accept") == blocks && fits(r, p) {
					return Ruling{Allow: !blocks, By: "set", N: i + 1, Set: id, Rule: &r}
				}
			}
		}
	}
	policy := fw.DefaultIn
	if p.Direction == "out" {
		policy = fw.DefaultOut
	}
	return Ruling{Allow: policy != "drop", By: "default"}
}
