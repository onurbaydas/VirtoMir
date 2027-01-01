// Package flows sees and segments the network of the machines: who talks to whom (read from
// the kernel's connection table, never by changing it), rules proposed from that, segments by
// tag that become shared rule sets of the machine firewall, a watch mode that shows what a
// segment would block before it does, the answer to "why does this packet not get through?",
// and an intrusion detection and a web application firewall that run beside the traffic.
//
// Everything that reaches the host goes through small interfaces (World, Runner), and every
// command and file is made by a pure function, so all of it is tested without a network.
package flows

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Runner runs a command on the host.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Machine is a machine as the traffic page needs it.
type Machine struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	On       bool     `json:"on"`
	NICs     []NIC    `json:"nics"`
	Profiles []string `json:"profiles,omitempty"`
	Project  string   `json:"project,omitempty"`
	// Host names the other member of the cluster it runs on ("" = this host): its addresses
	// count as a source, its firewall is that host's business.
	Host string `json:"host,omitempty"`
}

// NIC is one adapter.
type NIC struct {
	Network   string       `json:"network,omitempty"`
	Bridge    string       `json:"bridge,omitempty"`
	MAC       string       `json:"mac,omitempty"`
	Addresses []netip.Addr `json:"addresses"`
}

// Addresses are all its addresses that others can reach it by.
func (m Machine) Addresses() []netip.Addr {
	var out []netip.Addr
	for _, n := range m.NICs {
		for _, a := range n.Addresses {
			if a = a.Unmap().WithZone(""); a.IsValid() && !a.IsLinkLocalUnicast() && !a.IsLoopback() && !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// Parties of a flow are short strings, so weeks of them stay small: "m:<uuid>" a machine,
// "a:<address>" something outside, "host" this host, "outside" what no longer fits one by one.
const (
	partyHost    = "host"
	partyOutside = "outside"
	kindMachine  = "m:"
	kindAddress  = "a:"
)

// MachineParty is the party of a machine.
func MachineParty(id string) string { return kindMachine + id }

// AddressParty is the party of an address outside.
func AddressParty(a netip.Addr) string { return kindAddress + a.String() }

func machineOf(p string) (string, bool) { return strings.CutPrefix(p, kindMachine) }

func addressOf(p string) (netip.Addr, bool) {
	s, ok := strings.CutPrefix(p, kindAddress)
	if !ok {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(s)
	return a, err == nil
}

// Flow is everything one party sent to one port of another.
type Flow struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Protocol string `json:"protocol"` // tcp, udp, icmp or the protocol's number
	// Port is the one the target answers on (0: the protocol has none, or many were folded).
	Port  int   `json:"port,omitempty"`
	Conns int64 `json:"conns"`
	// Bytes in both directions; 0 when the kernel does not count them.
	Bytes int64 `json:"bytes,omitempty"`
	// Unanswered are the connections nobody answered.
	Unanswered int64     `json:"unanswered,omitempty"`
	First      time.Time `json:"first"`
	Last       time.Time `json:"last"`
}

type flowKey struct {
	from, to, protocol string
	port               int
}

func (f Flow) key() flowKey { return flowKey{f.From, f.To, f.Protocol, f.Port} }

func (f *Flow) add(o Flow) {
	f.Conns += o.Conns
	f.Bytes += o.Bytes
	f.Unanswered = max(0, f.Unanswered+o.Unanswered)
	if f.First.IsZero() || !o.First.IsZero() && o.First.Before(f.First) {
		f.First = o.First
	}
	if o.Last.After(f.Last) {
		f.Last = o.Last
	}
}

// Conn is one connection as the kernel knows it.
type Conn struct {
	Protocol string
	// From and To are the connection as it was opened; Peer is who answers it (another
	// address than To behind a port forward).
	From, To, Peer netip.AddrPort
	Bytes          uint64
	Answered       bool
	// Counted: the kernel gave byte counters.
	Counted bool
}

// target is who really gets the connection.
func (c Conn) target() netip.AddrPort {
	if c.Peer.IsValid() {
		return c.Peer
	}
	return c.To
}

func invalidf(format string, a ...any) error { return sharedstore.Invalidf(format, a...) }

// Errors for the API.
var (
	ErrInvalid  = sharedstore.ErrInvalid
	ErrNotFound = sharedstore.ErrNotFound
	ErrConflict = sharedstore.ErrExists
)

// DHCP answers and pings keep a machine working that lets only named traffic in.
var (
	dhcpRule = virt.FirewallRule{Direction: "in", Action: "accept", Protocol: "udp", Ports: "68", Comment: "DHCP answers"}
	pingRule = virt.FirewallRule{Direction: "in", Action: "accept", Protocol: "icmp", Comment: "Ping and network errors"}
)
