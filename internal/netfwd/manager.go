package netfwd

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runner runs a command on the host.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Net is a network of the host as the forwards need it.
type Net struct {
	Name    string
	Bridge  string
	Mode    string
	Active  bool
	Subnets []netip.Prefix
}

// NIC is an adapter of a machine.
type NIC struct {
	Machine, Network string
	Addresses        []netip.Addr
}

// View is a forward with what became of it.
type View struct {
	Forward
	To      string `json:"to,omitempty"` // the address it goes to now
	Problem string `json:"problem,omitempty"`
}

// Manager keeps the rules in place: after a reboot, when an address changes, and when
// libvirt writes its own rules anew.
type Manager struct {
	Store  *Store
	Runner Runner
	Log    *slog.Logger
	// Look returns the host's networks and the machines' addresses.
	Look func(ctx context.Context) ([]Net, []NIC, error)

	mu      sync.Mutex
	applied string
	err     string
	views   []View
}

// Allowed modes: the host routes these networks itself.
func routed(mode string) bool { return mode == "nat" || mode == "route" || mode == "open" }

// Resolve finds each forward's address now.
func Resolve(fs []Forward, nets []Net, nics []NIC) ([]Target, []View) {
	var ts []Target
	views := make([]View, 0, len(fs))
	for _, f := range fs {
		v := View{Forward: f}
		i := slices.IndexFunc(nets, func(n Net) bool { return n.Name == f.Network })
		switch {
		case i < 0:
			v.Problem = "The network " + f.Network + " is gone."
		case !routed(nets[i].Mode):
			v.Problem = "Only NAT and routed networks have port forwards."
		case !nets[i].Active:
			v.Problem = "The network is stopped."
		default:
			to, why := address(f, nets[i], nics)
			if why != "" {
				v.Problem = why
				break
			}
			v.To = to.String()
			ts = append(ts, Target{Forward: f, To: to, Bridge: nets[i].Bridge})
		}
		views = append(views, v)
	}
	return ts, views
}

func address(f Forward, n Net, nics []NIC) (netip.Addr, string) {
	inside := func(a netip.Addr) bool {
		return slices.ContainsFunc(n.Subnets, func(p netip.Prefix) bool { return p.Contains(a) })
	}
	wantV6 := false
	if h, err := netip.ParseAddr(f.HostAddress); err == nil {
		wantV6 = h.Is6()
	}
	if f.Address != "" {
		a, err := netip.ParseAddr(f.Address)
		if err != nil || !inside(a) {
			return a, f.Address + " is not on this network."
		}
		return a, ""
	}
	var best netip.Addr
	seen := false
	for _, c := range nics {
		if c.Machine != f.Machine {
			continue
		}
		seen = true
		if c.Network != f.Network {
			continue
		}
		for _, a := range c.Addresses {
			if inside(a) && (!best.IsValid() || a.Is6() == wantV6 && best.Is6() != wantV6) {
				best = a
			}
		}
	}
	switch {
	case !seen:
		return best, "The machine is not on this host, or has no adapter on this network."
	case !best.IsValid():
		return best, "The machine has no address yet: it is off, or still starting."
	case f.HostAddress != "" && best.Is6() != wantV6:
		return best, "The machine has no address of the same family as the host address."
	}
	return best, ""
}

// Refresh brings the rules up to date.
func (m *Manager) Refresh(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	fs := m.Store.List()
	var ts []Target
	if len(fs) > 0 {
		nets, nics, err := m.Look(ctx)
		if err != nil {
			return err // libvirt is away: the rules stay as they are
		}
		ts, m.views = Resolve(fs, nets, nics)
	} else {
		m.views = nil
	}
	text := Ruleset(ts)
	if text != m.applied || len(ts) > 0 && !m.present(ctx) {
		if len(ts) == 0 && m.applied == "" && !m.present(ctx) {
			m.applied = text
		} else if err := m.load(ctx, text); err != nil {
			m.err = err.Error()
			return err
		} else {
			m.applied = text
		}
	}
	m.err = ""
	if len(ts) > 0 {
		m.letThrough(ctx, ts)
	}
	return nil
}

func (m *Manager) present(ctx context.Context) bool {
	_, err := m.Runner.Run(ctx, "nft", "list", "table", "inet", Table)
	return err == nil
}

func (m *Manager) load(ctx context.Context, text string) error {
	f, err := os.CreateTemp("", "virtomir-forward-*.nft")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if _, err := m.Runner.Run(ctx, "nft", "-f", f.Name()); err != nil {
		return fmt.Errorf("nftables did not take the port forwards: %w", err)
	}
	return nil
}

const mark = "virtomir-forward"

// letThrough makes libvirt's own firewall accept forwarded connections: it rejects what comes
// from outside to a NAT network, and an accept in another table does not change that. The
// rule must stand before libvirt's, which adds its own at the top whenever a network starts.
func (m *Manager) letThrough(ctx context.Context, ts []Target) {
	for _, fam := range []struct{ nft, iptables string }{{"ip", "iptables"}, {"ip6", "ip6tables"}} {
		if !slices.ContainsFunc(ts, func(t Target) bool { return t.To.Is6() == (fam.nft == "ip6") }) {
			continue
		}
		if out, err := m.Runner.Run(ctx, "nft", "-a", "list", "chain", fam.nft, "libvirt_network", "guest_input"); err == nil {
			first, handles := markedRules(string(out))
			if first && len(handles) == 1 {
				continue
			}
			for _, h := range handles {
				_, _ = m.Runner.Run(ctx, "nft", "delete", "rule", fam.nft, "libvirt_network", "guest_input", "handle", h)
			}
			if _, err := m.Runner.Run(ctx, "nft", "insert", "rule", fam.nft, "libvirt_network", "guest_input", "ct", "status", "dnat", "accept", "comment", `"`+mark+`"`); err != nil {
				m.Log.Warn("port forwards: libvirt's firewall", "err", err)
			}
			continue
		}
		out, err := m.Runner.Run(ctx, fam.iptables, "-w", "-S", "LIBVIRT_FWI")
		if err != nil {
			continue // no libvirt rules of this kind here
		}
		var rules []string
		for l := range strings.Lines(string(out)) {
			if strings.HasPrefix(l, "-A ") {
				rules = append(rules, l)
			}
		}
		if len(rules) > 0 && strings.Contains(rules[0], mark) {
			continue
		}
		rule := []string{"LIBVIRT_FWI", "-m", "conntrack", "--ctstate", "DNAT", "-m", "comment", "--comment", mark, "-j", "ACCEPT"}
		for _, l := range rules {
			if strings.Contains(l, mark) {
				_, _ = m.Runner.Run(ctx, fam.iptables, append([]string{"-w", "-D"}, rule...)...)
			}
		}
		if _, err := m.Runner.Run(ctx, fam.iptables, append([]string{"-w", "-I"}, rule...)...); err != nil {
			m.Log.Warn("port forwards: libvirt's firewall", "err", err)
		}
	}
}

// markedRules reads `nft -a list chain`: whether the first rule is ours, and our handles.
func markedRules(out string) (first bool, handles []string) {
	n := 0
	for l := range strings.Lines(out) {
		l = strings.TrimSpace(l)
		rule, handle, ok := strings.Cut(l, "# handle ")
		if !ok || strings.HasPrefix(l, "table ") || strings.HasPrefix(l, "chain ") {
			continue
		}
		if strings.Contains(rule, mark) {
			first = first || n == 0
			handles = append(handles, strings.TrimSpace(handle))
		}
		n++
	}
	return first, handles
}

// Views lists the forwards with where they go now.
func (m *Manager) Views() []View {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Clone(m.views)
	if m.err != "" {
		for i := range out {
			if out[i].Problem == "" {
				out[i].Problem = m.err
			}
		}
	}
	if out == nil {
		out = []View{}
	}
	return out
}

// Run keeps the rules in place until ctx ends. They stay when VirtoMir stops.
func (m *Manager) Run(ctx context.Context) {
	last := ""
	for {
		msg := ""
		if err := m.Refresh(ctx); err != nil {
			msg = err.Error()
		}
		if msg != "" && msg != last {
			m.Log.Warn("port forwards", "err", msg)
		}
		last = msg
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

// Drop removes the forwards that match, for a deleted machine or network.
func (m *Manager) Drop(ctx context.Context, match func(Forward) bool) {
	n := 0
	for _, f := range m.Store.List() {
		if match(f) && m.Store.Delete(f.ID) == nil {
			n++
		}
	}
	if n > 0 {
		_ = m.Refresh(ctx)
	}
}

// ProcNet is where the kernel lists the host's sockets.
var ProcNet = "/proc/net"

// Listening returns a port of [from, to] that a program of the host itself listens on
// (0 = none): a forward would take it away from the outside.
func Listening(protocol string, from, to int) int {
	for _, name := range map[string][]string{"tcp": {"tcp", "tcp6"}, "udp": {"udp", "udp6"}}[protocol] {
		f, err := os.Open(filepath.Join(ProcNet, name))
		if err != nil {
			continue
		}
		p := listening(f, protocol, from, to)
		f.Close()
		if p != 0 {
			return p
		}
	}
	return 0
}

func listening(r io.Reader, protocol string, from, to int) int {
	want := "0A" // LISTEN
	if protocol == "udp" {
		want = "07" // unconnected
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != want {
			continue
		}
		ip, port, ok := strings.Cut(f[1], ":")
		n, err := strconv.ParseInt(port, 16, 32)
		if !ok || err != nil || int(n) < from || int(n) > to || loopback(ip) {
			continue
		}
		return int(n)
	}
	return 0
}

// loopback reads the kernel's hexadecimal address (little-endian words).
func loopback(s string) bool {
	b, err := hex.DecodeString(s)
	if err != nil {
		return false
	}
	if len(b) == 4 {
		return b[3] == 127
	}
	return s == "00000000000000000000000001000000"
}
