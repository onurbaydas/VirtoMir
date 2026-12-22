// Package netfwd forwards ports of the host to machines on its NAT and routed networks (#62):
// "host port 8080 → web1 port 80". The rules stand in an nftables table of VirtoMir's own; a
// machine is named by its UUID, so a forward follows its address when the lease changes.
package netfwd

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

// Forward is one port, or a range of ports, of the host that goes to a machine.
type Forward struct {
	ID       string `json:"id"`
	Network  string `json:"network"`
	Protocol string `json:"protocol"` // tcp, udp
	// HostPort is "8080" or a range "30000-30100".
	HostPort string `json:"hostPort"`
	// HostAddress limits it to one address of the host ("" = all).
	HostAddress string `json:"hostAddress,omitempty"`
	// Machine is the target's UUID; Address a fixed address instead, for something that is
	// not a machine of this host.
	Machine string `json:"machine,omitempty"`
	Address string `json:"address,omitempty"`
	// Port on the machine; a range keeps its numbers ("" or 0).
	Port int `json:"port,omitempty"`
	// From lets only these networks in (empty = everyone).
	From    []string  `json:"from,omitempty"`
	Comment string    `json:"comment,omitempty"`
	Created time.Time `json:"created"`
}

// Key and Label make a forward an item of a stored list.
func (f Forward) Key() string   { return f.ID }
func (f Forward) Label() string { return fmt.Sprintf("%05d/%s", f.first(), f.Protocol) }

func (f Forward) first() int { a, _, _ := Ports(f.HostPort); return a }

// Store keeps this host's forwards.
type Store = sharedstore.Store[Forward]

// Open loads the forwards from path.
func Open(path string) (*Store, error) { return sharedstore.Open[Forward]("port forward", path) }

// Ports reads "8080" or "30000-30100".
func Ports(s string) (from, to int, err error) {
	a, b, isRange := strings.Cut(s, "-")
	from, err = strconv.Atoi(strings.TrimSpace(a))
	to = from
	if err == nil && isRange {
		to, err = strconv.Atoi(strings.TrimSpace(b))
	}
	if err != nil || from < 1 || to > 65535 || to < from {
		return 0, 0, sharedstore.Invalidf("%q is not a port or a range of ports (8080 or 30000-30100)", s)
	}
	return from, to, nil
}

// Validate checks a forward and brings it into its usual form.
func (f *Forward) Validate() error {
	bad := sharedstore.Invalidf
	from, to, err := Ports(f.HostPort)
	if err != nil {
		return err
	}
	f.HostPort = strconv.Itoa(from)
	if to != from {
		f.HostPort += "-" + strconv.Itoa(to)
		if f.Port != 0 && f.Port != from {
			return bad("a range keeps its port numbers on the machine: leave its port empty")
		}
		f.Port = 0
	} else if f.Port == 0 {
		f.Port = from
	}
	switch {
	case f.Network == "":
		return bad("choose the network")
	case f.Protocol != "tcp" && f.Protocol != "udp":
		return bad("the protocol is tcp or udp")
	case f.Port < 0 || f.Port > 65535:
		return bad("the machine's port is 1 to 65535")
	case (f.Machine == "") == (f.Address == ""):
		return bad("choose a machine, or give an address")
	case len(f.Comment) > 100 || strings.ContainsAny(f.Comment, "\"\\\n\r"):
		return bad("the note is one line without quotes, at most 100 characters")
	}
	for _, a := range []string{f.Address, f.HostAddress} {
		if a == "" {
			continue
		}
		if ip, err := netip.ParseAddr(a); err != nil || ip.Zone() != "" {
			return bad("%q is not an IP address", a)
		}
	}
	for i, n := range f.From {
		p, err := netip.ParsePrefix(n)
		if err != nil {
			ip, err2 := netip.ParseAddr(n)
			if err2 != nil || ip.Zone() != "" {
				return bad("%q is not a network such as 192.168.1.0/24", n)
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		f.From[i] = p.Masked().String()
	}
	return nil
}

// Clash returns the forward of list that takes some of f's ports already.
func Clash(list []Forward, f Forward) (Forward, bool) {
	a, b, _ := Ports(f.HostPort)
	i := slices.IndexFunc(list, func(o Forward) bool {
		c, d, _ := Ports(o.HostPort)
		return o.ID != f.ID && o.Protocol == f.Protocol && a <= d && c <= b &&
			(o.HostAddress == "" || f.HostAddress == "" || o.HostAddress == f.HostAddress)
	})
	if i < 0 {
		return Forward{}, false
	}
	return list[i], true
}

// Target is a forward with the address and bridge it goes to now.
type Target struct {
	Forward
	To     netip.Addr
	Bridge string
}

// Table is the nftables table the rules stand in.
const Table = "virtomir_forward"

// Ruleset writes the table; it replaces the one before in one transaction.
func Ruleset(ts []Target) string {
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %s\ndelete table inet %s\n", Table, Table)
	if len(ts) == 0 {
		return b.String()
	}
	fmt.Fprintf(&b, "table inet %s {\n", Table)
	chain := func(name, hook, first string) {
		fmt.Fprintf(&b, "\tchain %s {\n\t\ttype nat hook %s priority -110; policy accept;\n%s", name, hook, first)
		for _, t := range ts {
			fmt.Fprintf(&b, "\t\t%s\n", t.rule())
		}
		b.WriteString("\t}\n")
	}
	chain("prerouting", "prerouting", "")
	chain("output", "output", "\t\tip daddr 127.0.0.0/8 accept\n\t\tip6 daddr ::1 accept\n")
	// A machine that calls the host's port of a machine on its own network must see the
	// answer come from the host.
	b.WriteString("\tchain postrouting {\n\t\ttype nat hook postrouting priority 90; policy accept;\n")
	var seen []string
	for _, t := range ts {
		if t.Bridge != "" && !slices.Contains(seen, t.Bridge) {
			seen = append(seen, t.Bridge)
			fmt.Fprintf(&b, "\t\tiifname %q oifname %q ct status dnat masquerade\n", t.Bridge, t.Bridge)
		}
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

func (t Target) rule() string {
	fam := "ip"
	nf := "ipv4"
	if t.To.Is6() {
		fam, nf = "ip6", "ipv6"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "meta nfproto %s ", nf)
	if t.HostAddress != "" {
		fmt.Fprintf(&b, "%s daddr %s ", fam, t.HostAddress)
	} else {
		b.WriteString("fib daddr type local ")
	}
	var from []string
	for _, n := range t.From {
		if p, err := netip.ParsePrefix(n); err == nil && p.Addr().Is6() == t.To.Is6() {
			from = append(from, n)
		}
	}
	if len(t.From) > 0 {
		if len(from) == 0 {
			return "# " + t.ID + ": no source network of its address family"
		}
		fmt.Fprintf(&b, "%s saddr { %s } ", fam, strings.Join(from, ", "))
	}
	fmt.Fprintf(&b, "%s dport %s dnat %s to ", t.Protocol, t.HostPort, fam)
	switch {
	case strings.Contains(t.HostPort, "-"):
		b.WriteString(t.To.String())
	case t.To.Is6():
		fmt.Fprintf(&b, "[%s]:%d", t.To, t.Port)
	default:
		fmt.Fprintf(&b, "%s:%d", t.To, t.Port)
	}
	fmt.Fprintf(&b, " comment %q", "virtomir "+t.ID)
	return b.String()
}
