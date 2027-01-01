package connect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// Network is a private network of servers over WireGuard. Everything in it reaches everything
// else: directly where one of the two has an address the other can call, and else through a
// member that both can.
type Network struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Device is the interface on every member.
	Device string       `json:"device"`
	CIDR   netip.Prefix `json:"cidr"`
	Port   int          `json:"port"`
	// Hub is the member all traffic goes through; empty: a mesh.
	Hub     string    `json:"hub,omitempty"`
	Members []Member  `json:"members"`
	Devices []Device  `json:"devices"`
	Created time.Time `json:"created"`
	// Stale are members that do not have the newest configuration yet; they get it when they
	// can be reached again.
	Stale []string `json:"stale,omitempty"`
	// Leaving are the servers that still have it, once it is deleted.
	Leaving []string `json:"leaving,omitempty"`
}

// Member is a server in it.
type Member struct {
	Server  string     `json:"server"`
	Address netip.Addr `json:"address"`
	// Endpoint is where the others call it; empty: it is behind NAT and calls them.
	Endpoint  string `json:"endpoint,omitempty"`
	PublicKey string `json:"publicKey"`
	// Networks behind it that the others reach through it.
	Networks []netip.Prefix `json:"networks,omitempty"`
	KeyMade  time.Time      `json:"keyMade"`
}

// Device is a phone or a laptop. Its private key was shown once and is kept nowhere.
type Device struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Address   netip.Addr `json:"address"`
	PublicKey string     `json:"publicKey"`
	// Gateway is the member it calls.
	Gateway string `json:"gateway"`
	// Full: all of its traffic goes through the gateway.
	Full    bool      `json:"full"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires,omitzero"`
}

func (n Network) index(server string) int {
	return slices.IndexFunc(n.Members, func(m Member) bool { return m.Server == server })
}

// relay carries what two members behind NAT say to each other: the hub, or the first member
// that both can call. -1: there is none.
func (n Network) relay() int {
	if n.Hub != "" {
		return n.index(n.Hub)
	}
	return slices.IndexFunc(n.Members, func(m Member) bool { return m.Endpoint != "" })
}

// next is the member that a hands what is for b.
func (n Network) next(a, b int) int {
	r := n.relay()
	if n.Hub != "" {
		if a == r {
			return b
		}
		return r
	}
	if n.Members[a].Endpoint != "" || n.Members[b].Endpoint != "" {
		return b
	}
	return r
}

// forwards: the member passes on what is for others.
func (n Network) forwards(i int) bool {
	if len(n.Members[i].Networks) > 0 {
		return true
	}
	if slices.ContainsFunc(n.Devices, func(d Device) bool { return d.Gateway == n.Members[i].Server }) {
		return true
	}
	for a := range n.Members {
		for b := range n.Members {
			if a != b && a != i && b != i && n.next(a, b) == i {
				return true
			}
		}
	}
	return false
}

// hides: what leaves this member's side of the network carries the member's own address, so
// that the Internet and the networks behind it know the way back.
func (n Network) hides(i int) bool {
	return len(n.Members[i].Networks) > 0 || slices.ContainsFunc(n.Devices, func(d Device) bool { return d.Full && d.Gateway == n.Members[i].Server })
}

func one(a netip.Addr) netip.Prefix { return netip.PrefixFrom(a, a.BitLen()) }

// keyPlace is where the server puts its private key, which this host never sees.
const keyPlace = "@KEY@"

func hostPort(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

// Config is what stands in /etc/wireguard of a member.
func (n Network) Config(server string, name func(string) string) string {
	i := n.index(server)
	me := n.Members[i]
	allowed := make([][]netip.Prefix, len(n.Members))
	routes := []netip.Prefix{}
	for j, m := range n.Members {
		if j == i {
			continue
		}
		k := n.next(i, j)
		allowed[k] = append(append(allowed[k], one(m.Address)), m.Networks...)
		routes = append(routes, m.Networks...)
	}
	for _, d := range n.Devices {
		if g := n.index(d.Gateway); g != i && g >= 0 {
			k := n.next(i, g)
			allowed[k] = append(allowed[k], one(d.Address))
		}
	}
	b := &strings.Builder{}
	fmt.Fprintf(b, "# VirtoMir: private network %s. Changes made here are lost with the next one made there.\n", label(n.Name))
	// Routes are only set when the interface starts: this line tells when that is needed.
	fmt.Fprintf(b, "#routes %s\n", strings.Join(texts(routes), " "))
	fmt.Fprintf(b, "[Interface]\nAddress = %s\nListenPort = %d\nPrivateKey = %s\n", netip.PrefixFrom(me.Address, n.CIDR.Bits()), n.Port, keyPlace)
	if n.forwards(i) {
		up, down := n.forwardRules(n.hides(i))
		fmt.Fprintf(b, "PostUp = %s\nPostDown = %s\n", up, down)
	}
	for j, m := range n.Members {
		if len(allowed[j]) == 0 {
			continue
		}
		fmt.Fprintf(b, "\n# %s\n[Peer]\nPublicKey = %s\n", label(name(m.Server)), m.PublicKey)
		if m.Endpoint != "" {
			// Kept alive also without NAT: a handshake that stays away tells that something is wrong.
			fmt.Fprintf(b, "Endpoint = %s\nPersistentKeepalive = 25\n", hostPort(m.Endpoint, n.Port))
		}
		fmt.Fprintf(b, "AllowedIPs = %s\n", strings.Join(texts(allowed[j]), ", "))
	}
	for _, d := range n.Devices {
		if d.Gateway == server {
			fmt.Fprintf(b, "\n# %s\n[Peer]\nPublicKey = %s\nAllowedIPs = %s\n", label(d.Name), d.PublicKey, one(d.Address))
		}
	}
	return b.String()
}

// forwardRules let traffic pass while the interface is up. No '#' may stand in them: wg-quick
// takes it for a comment. RHEL 10 has only nftables left.
func (n Network) forwardRules(hide bool) (up, down string) {
	up = "sysctl -q -w net.ipv4.ip_forward=1; if iptables -S FORWARD >/dev/null 2>&1; then iptables -I FORWARD -i %i -j ACCEPT; iptables -I FORWARD -o %i -j ACCEPT;"
	if hide {
		up += " iptables -t nat -A POSTROUTING -s " + n.CIDR.String() + " ! -o %i -j MASQUERADE; else nft add table ip virtomir-%i; nft 'add chain ip virtomir-%i nat { type nat hook postrouting priority 100 ; }'; nft 'add rule ip virtomir-%i nat ip saddr " + n.CIDR.String() + " oifname != \"%i\" masquerade';"
	}
	return up + " fi", strings.ReplaceAll(n.cleanRules(), n.Device, "%i")
}

// cleanRules takes every rule of the interface away, however many there are.
func (n Network) cleanRules() string {
	d := n.Device
	return "while iptables -D FORWARD -i " + d + " -j ACCEPT 2>/dev/null; do :; done; while iptables -D FORWARD -o " + d + " -j ACCEPT 2>/dev/null; do :; done; while iptables -t nat -D POSTROUTING -s " + n.CIDR.String() + " ! -o " + d + " -j MASQUERADE 2>/dev/null; do :; done; nft delete table ip virtomir-" + d + " 2>/dev/null || true"
}

// Profile is what a device imports.
func (n Network) Profile(d Device, private, dns string) string {
	g := n.Members[n.index(d.Gateway)]
	b := &strings.Builder{}
	fmt.Fprintf(b, "[Interface]\nPrivateKey = %s\nAddress = %s\n", private, one(d.Address))
	if dns != "" {
		fmt.Fprintf(b, "DNS = %s\n", dns)
	}
	to := []string{n.CIDR.String()}
	for _, m := range n.Members {
		to = append(to, texts(m.Networks)...)
	}
	if d.Full {
		to = []string{"0.0.0.0/0", "::/0"} // IPv6 goes in too, and ends there: it must not go around
	}
	fmt.Fprintf(b, "\n[Peer]\nPublicKey = %s\nEndpoint = %s\nAllowedIPs = %s\nPersistentKeepalive = 25\n", g.PublicKey, hostPort(g.Endpoint, n.Port), strings.Join(to, ", "))
	return b.String()
}

// free is the next address nobody has.
func (n Network) free() (netip.Addr, error) {
	used := map[netip.Addr]bool{n.CIDR.Masked().Addr(): true}
	for _, m := range n.Members {
		used[m.Address] = true
	}
	for _, d := range n.Devices {
		used[d.Address] = true
	}
	for a := n.CIDR.Masked().Addr().Next(); n.CIDR.Contains(a) && n.CIDR.Contains(a.Next()); a = a.Next() {
		if !used[a] {
			return a, nil
		}
	}
	return netip.Addr{}, admin.Refusedf("the network %s is full", n.CIDR)
}

func (n Network) check() error {
	if err := checkName(n.Name); err != nil {
		return err
	}
	if len(n.Members) < 1 || len(n.Members) > 60 {
		return admin.Invalidf("choose the servers to join, 60 at most")
	}
	if n.relay() < 0 {
		return admin.Invalidf("at least one server needs an address that the others can call; with all of them behind NAT nobody can begin")
	}
	if n.Hub != "" && n.Members[n.relay()].Endpoint == "" {
		return admin.Invalidf("the server in the middle needs an address that the others can call")
	}
	seen, behind := map[string]bool{}, []netip.Prefix{n.CIDR}
	for _, m := range n.Members {
		if err := checkServer(m.Server); err != nil {
			return err
		}
		if seen[m.Server] {
			return admin.Invalidf("a server is in the network once")
		}
		seen[m.Server] = true
		if m.Endpoint != "" {
			if err := checkHost(m.Endpoint); err != nil {
				return err
			}
		}
		for _, p := range m.Networks {
			if !p.Addr().Is4() || p.Bits() < 8 {
				return admin.Invalidf("%s cannot be shared: choose an IPv4 network, not everything", p)
			}
			if slices.ContainsFunc(behind, p.Overlaps) {
				return admin.Invalidf("%s overlaps another network that is reached here", p)
			}
			behind = append(behind, p)
		}
	}
	return nil
}

// clash compares a network with what its members reach already. A route there would lead
// somewhere else from then on, perhaps the way VirtoMir comes in.
func (n Network) clash(facts map[string]Facts, name func(string) string) error {
	for _, m := range n.Members {
		for _, r := range facts[m.Server].Routes {
			if r.Device == n.Device {
				continue
			}
			if r.Network.Overlaps(n.CIDR) {
				return admin.Refusedf("%s reaches %s already, which overlaps %s: choose another range, or let VirtoMir choose", name(m.Server), r.Network, n.CIDR)
			}
			for _, o := range n.Members {
				if o.Server == m.Server {
					continue
				}
				for _, p := range o.Networks {
					if r.Network.Overlaps(p) {
						return admin.Refusedf("%s has its own %s, so it cannot reach %s behind %s", name(m.Server), r.Network, p, name(o.Server))
					}
				}
			}
		}
	}
	return nil
}

// ---- On the servers --------------------------------------------------------------------------

const makeKeyScript = `command -v wg-quick >/dev/null 2>&1 || { echo "WireGuard is not installed on this server." >&2; exit 1; }
umask 077; mkdir -p /etc/wireguard; k=/etc/wireguard/$1.key
if [ "$2" = new ]; then k=$k.next; rm -f "$k"; fi
[ -s "$k" ] || wg genkey >"$k" || exit 1; wg pubkey <"$k"`

// makeKey makes a member's key there and returns the public half.
func makeKey(ctx context.Context, h admin.Host, device string, again bool) (string, error) {
	out, err := admin.Script(ctx, h, nil, makeKeyScript, device, map[bool]string{true: "new"}[again])
	if err != nil {
		return "", err
	}
	k := strings.TrimSpace(string(out))
	if !keyRE.MatchString(k) {
		return "", admin.Refusedf("the server made no key")
	}
	return k, nil
}

// joinScript puts a configuration in place: $1 device, $2 port, $3 "new" for the key that waits.
// Without a change of the interface itself the connections stay up.
const joinScript = `f=/etc/wireguard/$1.conf; k=/etc/wireguard/$1.key; umask 077
[ -e "$f" ] || [ ! -e "/sys/class/net/$1" ] || { echo "There is another interface $1 already." >&2; exit 1; }
[ "$3" != new ] || mv -f "$k.next" "$k" || exit 1
IFS= read -r key <"$k" && [ -n "$key" ] || { echo "The key of this server is gone: change its key once." >&2; exit 1; }
n=$(mktemp /etc/wireguard/new.XXXXXX) || exit 1
while IFS= read -r l; do case $l in "PrivateKey = ` + keyPlace + `") printf 'PrivateKey = %s\n' "$key" ;; *) printf '%s\n' "$l" ;; esac; done >"$n"
top() { sed -e '/^\[Peer\]/,$d' -e '/^# /d' "$1"; }
if [ -e "$f" ] && [ -e "/sys/class/net/$1" ] && [ "$(top "$f")" = "$(top "$n")" ]; then
  mv -f "$n" "$f"; t=$(mktemp) && wg-quick strip "$1" >"$t" && wg syncconf "$1" "$t"; r=$?; rm -f "$t"; [ $r = 0 ] || exit 1
else
  systemctl stop "wg-quick@$1" >/dev/null 2>&1; mv -f "$n" "$f"
  systemctl enable "wg-quick@$1" >/dev/null 2>&1; systemctl start "wg-quick@$1" || { ! command -v journalctl >/dev/null || journalctl -u "wg-quick@$1" -n 5 --no-pager -o cat; exit 1; }
fi`

const joinPorts = `
openport "$2/udp" || exit 1
if fwd; then firewall-cmd -q --permanent --zone=trusted --add-interface="$1" && firewall-cmd -q --zone=trusted --add-interface="$1" || exit 1
elif ufwon; then ufw allow in on "$1" >/dev/null; ufw route allow in on "$1" >/dev/null; fi; true`

const leaveScript = `systemctl disable --now "wg-quick@$1" >/dev/null 2>&1; ip link del "$1" 2>/dev/null
rm -f "/etc/wireguard/$1.conf" "/etc/wireguard/$1.key" "/etc/wireguard/$1.key.next"
closeport "$2/udp"
if fwd; then firewall-cmd -q --permanent --zone=trusted --remove-interface="$1"; firewall-cmd -q --zone=trusted --remove-interface="$1"
elif ufwon; then ufw delete allow in on "$1" >/dev/null; ufw route delete allow in on "$1" >/dev/null; fi; true`

func (n Network) trial(what string) admin.Risky {
	d := n.Device
	return admin.Risky{What: what, Firewall: true, Paths: []string{"/etc/wireguard/" + d + ".conf", "/etc/wireguard/" + d + ".key"},
		Before: `systemctl is-active -q wg-quick@` + d + ` && echo tunnel=1; true`,
		Restore: `tunnel=; . "$d/state"; systemctl stop wg-quick@` + d + `; ip link del ` + d + `; ` + n.cleanRules() + `
if [ -n "$tunnel" ]; then systemctl enable wg-quick@` + d + `; systemctl start wg-quick@` + d + `; else systemctl disable wg-quick@` + d + `; fi`}
}

func (n Network) join(server string, name func(string) string, again bool) change {
	return change{server: server, risky: n.trial("Private network " + label(n.Name)), in: []byte(n.Config(server, name)),
		apply: joinScript + joinPorts, args: []string{n.Device, strconv.Itoa(n.Port), map[bool]string{true: "new"}[again]}}
}

func (n Network) leave(server string) change {
	return change{server: server, risky: n.trial("Leave the private network " + label(n.Name)), apply: leaveScript, args: []string{n.Device, strconv.Itoa(n.Port)}}
}

// ---- Changes ---------------------------------------------------------------------------------

// NewNetwork is one to make.
type NewNetwork struct {
	Name string `json:"name"`
	// CIDR is the range of addresses; empty: one that is free on every server.
	CIDR    string      `json:"cidr"`
	Hub     string      `json:"hub"`
	Members []NewMember `json:"members"`
}

// NewMember is a server to let in.
type NewMember struct {
	Server string `json:"server"`
	// Endpoint: where the others call it; empty: it is behind NAT.
	Endpoint string   `json:"endpoint"`
	Networks []string `json:"networks"`
}

func (x NewMember) member() (Member, error) {
	ps, err := networks(x.Networks)
	return Member{Server: x.Server, Endpoint: strings.TrimSpace(x.Endpoint), Networks: ps}, err
}

// Check refuses what could never work, before anything is asked.
func (x NewNetwork) Check() error {
	_, err := x.network()
	return err
}

func (x NewNetwork) network() (Network, error) {
	n := Network{ID: newID(), Name: strings.TrimSpace(x.Name), Hub: x.Hub, Devices: []Device{}}
	n.Device = "vwg" + n.ID
	if x.CIDR != "" {
		p, err := netip.ParsePrefix(x.CIDR)
		if err != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() && !shared.Contains(p.Addr()) || p.Bits() < 16 || p.Bits() > 29 {
			return n, admin.Invalidf("the range is a private one between /16 and /29, like 10.86.0.0/24")
		}
		n.CIDR = p.Masked()
	}
	for _, y := range x.Members {
		m, err := y.member()
		if err != nil {
			return n, err
		}
		n.Members = append(n.Members, m)
	}
	return n, n.check()
}

func (m *Manager) looks(ctx context.Context, ids []string) (map[string]Facts, error) {
	facts, got := map[string]Facts{}, make(chan func(), len(ids))
	errs := each(ids, func(id string) error {
		f, err := m.Look(ctx, id)
		got <- func() { facts[id] = f }
		return err
	})
	close(got)
	for f := range got {
		f()
	}
	return facts, m.firstOf(errs)
}

func (n Network) servers() []string {
	out := []string{}
	for _, m := range n.Members {
		out = append(out, m.Server)
	}
	return out
}

func (m *Manager) needWireGuard(ctx context.Context, w io.Writer, ids []string) error {
	for _, id := range ids {
		h, err := m.host(id)
		if err != nil {
			return err
		}
		if err := ensure(ctx, h, "wg-quick", func() error {
			say(w, "Installing WireGuard on %s…", m.o.Servers.Name(id))
			return admin.Install(ctx, h, "wireguard", w)
		}); err != nil {
			return fmt.Errorf("%s: %w", m.o.Servers.Name(id), err)
		}
	}
	return nil
}

// CreateNetwork joins servers.
func (m *Manager) CreateNetwork(ctx context.Context, x NewNetwork, w io.Writer) (Network, error) {
	n, err := x.network()
	if err != nil {
		return n, err
	}
	end, err := m.begin()
	if err != nil {
		return n, err
	}
	defer end()
	ids := n.servers()
	if err := m.needWireGuard(ctx, w, ids); err != nil {
		return n, err
	}
	say(w, "Looking at the networks of %d servers…", len(ids))
	facts, err := m.looks(ctx, ids)
	if err != nil {
		return n, err
	}
	used, ports := []netip.Prefix{}, [][]int{}
	for _, o := range m.State().Networks {
		used = append(used, o.CIDR)
		ports = append(ports, []int{o.Port})
	}
	for _, y := range n.Members {
		used = append(used, y.Networks...)
	}
	for _, f := range facts {
		ports = append(ports, f.UDPPorts)
		for _, r := range f.Routes {
			used = append(used, r.Network)
		}
	}
	if n.Port = freePort(51820, ports...); n.Port == 0 {
		return n, admin.Refusedf("the servers have no UDP port in common that is free")
	}
	if !n.CIDR.IsValid() {
		p, ok := FreeNetwork(used)
		if !ok {
			return n, admin.Refusedf("no private range is free on all of these servers: enter one")
		}
		n.CIDR = p
	}
	if err := n.clash(facts, m.o.Servers.Name); err != nil {
		return n, err
	}
	for i := range n.Members {
		if n.Members[i].Address, err = n.free(); err != nil {
			return n, err
		}
	}
	if err := m.keys(ctx, w, &n, ids); err != nil {
		m.dropKeys(ctx, n, ids)
		return n, err
	}
	say(w, "Joining the servers with %s…", n.CIDR)
	n.Created = m.now().UTC()
	if err := m.rollOut(ctx, w, nil, n, nil); err != nil {
		m.dropKeys(ctx, n, ids)
		return n, err
	}
	m.report(ctx, w, n)
	return n, nil
}

// dropKeys takes the keys of members back that were made for nothing.
func (m *Manager) dropKeys(ctx context.Context, n Network, ids []string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	_ = each(ids, func(id string) error {
		h, err := m.host(id)
		if err == nil {
			_, err = admin.Script(ctx, h, nil, `f=/etc/wireguard/$1; [ -e "$f.conf" ] || rm -f "$f.key"; rm -f "$f.key.next"`, n.Device)
		}
		return err
	})
}

func (m *Manager) keys(ctx context.Context, w io.Writer, n *Network, ids []string) error {
	say(w, "Making the keys, each on its own server…")
	got := make(chan [2]string, len(ids))
	errs := each(ids, func(id string) error {
		h, err := m.host(id)
		if err != nil {
			return err
		}
		k, err := makeKey(ctx, h, n.Device, false)
		got <- [2]string{id, k}
		return err
	})
	close(got)
	for g := range got {
		if i := n.index(g[0]); i >= 0 {
			n.Members[i].PublicKey, n.Members[i].KeyMade = g[1], m.now().UTC()
		}
	}
	return m.firstOf(errs)
}

// rollOut gives every member of next its configuration, takes it from those of old that left,
// and saves next. again names the member whose new key is used from now on.
func (m *Manager) rollOut(ctx context.Context, w io.Writer, old *Network, next Network, again []string) error {
	cs := []change{}
	for _, y := range next.Members {
		if old != nil && len(again) == 0 && old.index(y.Server) >= 0 && !slices.Contains(old.Stale, y.Server) &&
			old.Config(y.Server, m.o.Servers.Name) == next.Config(y.Server, m.o.Servers.Name) {
			continue
		}
		cs = append(cs, next.join(y.Server, m.o.Servers.Name, slices.Contains(again, y.Server)))
	}
	unsure, err := m.safely(ctx, w, cs)
	if err != nil {
		if old != nil && len(unsure) > 0 {
			m.warn("save the connections", m.stale(old.ID, unsure))
		}
		return err
	}
	next.Stale = nil
	return m.putNetwork(next)
}

func (m *Manager) putNetwork(n Network) error {
	return m.update(func(s *State) {
		if i := slices.IndexFunc(s.Networks, func(o Network) bool { return o.ID == n.ID }); i >= 0 {
			s.Networks[i] = n
		} else {
			s.Networks = append(s.Networks, n)
		}
	})
}

func (m *Manager) stale(id string, servers []string) error {
	return m.update(func(s *State) {
		for i := range s.Networks {
			if n := &s.Networks[i]; n.ID == id {
				for _, x := range servers {
					if n.index(x) >= 0 && !slices.Contains(n.Stale, x) {
						n.Stale = append(n.Stale, x)
					}
				}
			}
		}
	})
}

func (m *Manager) network(id string) (Network, error) {
	st := m.State()
	i := slices.IndexFunc(st.Networks, func(n Network) bool { return n.ID == id })
	if i < 0 {
		return Network{}, admin.NotFoundf("there is no such network")
	}
	return st.Networks[i], nil
}

// alive is a network that can be changed.
func (m *Manager) alive(id string) (Network, error) {
	n, err := m.network(id)
	if err == nil && len(n.Leaving) > 0 {
		err = admin.Refusedf("this network is being deleted")
	}
	return n, err
}

// AddMember lets a server in, or changes how one is reached and what is behind it.
func (m *Manager) AddMember(ctx context.Context, id string, x NewMember, w io.Writer) error {
	y, err := x.member()
	if err != nil {
		return err
	}
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	old, err := m.alive(id)
	if err != nil {
		return err
	}
	n := clone(old)
	fresh := n.index(y.Server) < 0
	if fresh {
		if y.Address, err = n.free(); err != nil {
			return err
		}
		n.Members = append(n.Members, y)
	} else {
		o := &n.Members[n.index(y.Server)]
		if y.Endpoint == "" && slices.ContainsFunc(n.Devices, func(d Device) bool { return d.Gateway == y.Server }) {
			return admin.Refusedf("devices call this server: it needs an address")
		}
		o.Endpoint, o.Networks = y.Endpoint, y.Networks
	}
	if err := n.check(); err != nil {
		return err
	}
	if err := m.needWireGuard(ctx, w, []string{y.Server}); err != nil {
		return err
	}
	facts, err := m.looks(ctx, n.servers())
	if err != nil {
		return err
	}
	if err := n.clash(facts, m.o.Servers.Name); err != nil {
		return err
	}
	if fresh {
		if slices.Contains(facts[y.Server].UDPPorts, n.Port) {
			return admin.Refusedf("something on %s uses UDP port %d of this network already", m.o.Servers.Name(y.Server), n.Port)
		}
		if err := m.keys(ctx, w, &n, []string{y.Server}); err != nil {
			return err
		}
	}
	if err := m.rollOut(ctx, w, &old, n, nil); err != nil {
		if fresh {
			m.dropKeys(ctx, n, []string{y.Server})
		}
		return err
	}
	m.report(ctx, w, n)
	return nil
}

// RemoveMember takes a server out. With force one that cannot be reached is only forgotten:
// the others no longer talk to it.
func (m *Manager) RemoveMember(ctx context.Context, id, server string, force bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	old, err := m.alive(id)
	if err != nil {
		return err
	}
	i := old.index(server)
	if i < 0 {
		return admin.NotFoundf("this server is not in the network")
	}
	n := clone(old)
	n.Members = slices.Delete(n.Members, i, i+1)
	if slices.ContainsFunc(n.Devices, func(d Device) bool { return d.Gateway == server }) {
		return admin.Refusedf("devices come in through %s: remove them first", m.o.Servers.Name(server))
	}
	if err := n.check(); err != nil {
		return admin.Refusedf("the network does not work without %s (%v): delete it instead", m.o.Servers.Name(server), err)
	}
	if err := m.notMyWay(old, []string{server}); err != nil {
		return err
	}
	// The others first: from then on nobody listens to it.
	if err := m.rollOut(ctx, w, &old, n, nil); err != nil {
		return err
	}
	if _, err := m.safely(ctx, w, []change{old.leave(server)}); err != nil {
		if force {
			say(w, "%v. It keeps its side, which leads nowhere now.", err)
			return nil
		}
		return fmt.Errorf("the others no longer talk to it, but its own side is still there: %w", err)
	}
	return nil
}

// notMyWay refuses to take a network away that VirtoMir itself uses to reach servers.
func (m *Manager) notMyWay(n Network, ids []string) error {
	for _, id := range ids {
		h, err := m.host(id)
		if err != nil {
			continue
		}
		if a, err := netip.ParseAddr(admin.Reached(h)); err == nil && n.CIDR.Contains(a) {
			return admin.Refusedf("VirtoMir reaches %s through this very network: change its address under Operating systems first", m.o.Servers.Name(id))
		}
	}
	return nil
}

// DeleteNetwork takes it away everywhere. With force, servers that cannot be reached keep
// their side, which leads nowhere.
func (m *Manager) DeleteNetwork(ctx context.Context, id string, force bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	n, err := m.network(id)
	if err != nil {
		return err
	}
	if err := m.notMyWay(n, n.servers()); err != nil {
		return err
	}
	if len(n.Leaving) == 0 {
		n.Leaving = n.servers()
	}
	errs := m.takeAway(ctx, n)
	if len(errs) == 0 {
		return nil
	}
	if !force {
		return fmt.Errorf("%d of %d servers still have it and lose it when they can be reached: %w", len(errs), len(n.Members), m.firstOf(errs))
	}
	for s, err := range errs {
		say(w, "%s keeps its side: %v", m.o.Servers.Name(s), err)
	}
	return m.forget(id)
}

func (m *Manager) forget(id string) error {
	return m.update(func(s *State) {
		s.Networks = slices.DeleteFunc(s.Networks, func(o Network) bool { return o.ID == id })
	})
}

// takeAway deletes a network from the servers that still have it.
func (m *Manager) takeAway(ctx context.Context, n Network) map[string]error {
	errs := each(n.Leaving, func(s string) error {
		_, err := m.safely(ctx, io.Discard, []change{n.leave(s)})
		return err
	})
	n.Leaving = slices.DeleteFunc(slices.Clone(n.Leaving), func(s string) bool { return errs[s] == nil })
	if len(n.Leaving) == 0 {
		m.warn("save the connections", m.forget(n.ID))
	} else {
		m.warn("save the connections", m.putNetwork(n))
	}
	return errs
}

// RotateKey gives a member a new key; devices that come in through it need a new profile, so
// that is refused unless it is wanted.
func (m *Manager) RotateKey(ctx context.Context, id, server string, evenDevices bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	old, err := m.alive(id)
	if err != nil {
		return err
	}
	i := old.index(server)
	if i < 0 {
		return admin.NotFoundf("this server is not in the network")
	}
	n := clone(old)
	if count := len(n.Devices) - len(slices.DeleteFunc(slices.Clone(n.Devices), func(d Device) bool { return d.Gateway == server })); count > 0 && !evenDevices {
		return admin.Refusedf("%d devices come in through %s and would each need a new profile", count, m.o.Servers.Name(server))
	}
	h, err := m.host(server)
	if err != nil {
		return err
	}
	k, err := makeKey(ctx, h, n.Device, true)
	if err != nil {
		return err
	}
	n.Members[i].PublicKey, n.Members[i].KeyMade = k, m.now().UTC()
	// Whoever does not learn the key in time would be cut off: all of them, or none.
	if err := m.rollOut(ctx, w, &old, n, []string{server}); err != nil {
		m.dropKeys(ctx, n, []string{server})
		return err
	}
	m.report(ctx, w, n)
	return nil
}

// ---- Devices ---------------------------------------------------------------------------------

// NewDevice is one to let in.
type NewDevice struct {
	Name    string `json:"name"`
	Gateway string `json:"gateway"`
	Full    bool   `json:"full"`
	DNS     string `json:"dns"`
	// Days until it is shut out; 0: never.
	Days int `json:"days"`
}

// AddDevice makes a profile. Its key exists only in the answer.
func (m *Manager) AddDevice(ctx context.Context, id string, x NewDevice) (d Device, profile string, err error) {
	x.Name = strings.TrimSpace(x.Name)
	if err := checkName(x.Name); err != nil {
		return d, "", err
	}
	if x.Days < 0 || x.Days > 3650 {
		return d, "", admin.Invalidf("a device is let in for up to 3650 days, or without an end")
	}
	if a, err := netip.ParseAddr(x.DNS); x.DNS != "" && (err != nil || a.Zone() != "") {
		return d, "", admin.Invalidf("%q is not the address of a DNS server", x.DNS)
	}
	end, err := m.begin()
	if err != nil {
		return d, "", err
	}
	defer end()
	old, err := m.alive(id)
	if err != nil {
		return d, "", err
	}
	n := clone(old)
	i := n.index(x.Gateway)
	if i < 0 || n.Members[i].Endpoint == "" {
		return d, "", admin.Invalidf("a device comes in through a server that can be called from outside")
	}
	if n.Hub != "" && x.Gateway != n.Hub {
		return d, "", admin.Invalidf("devices come in through the server in the middle")
	}
	if slices.ContainsFunc(n.Devices, func(o Device) bool { return strings.EqualFold(o.Name, x.Name) }) {
		return d, "", admin.Refusedf("there is a device %s already", x.Name)
	}
	key, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return d, "", err
	}
	d = Device{ID: newID(), Name: x.Name, PublicKey: key.PublicKey().String(), Gateway: x.Gateway, Full: x.Full, Created: m.now().UTC()}
	if d.Address, err = n.free(); err != nil {
		return d, "", err
	}
	if x.Days > 0 {
		d.Expires = d.Created.AddDate(0, 0, x.Days)
	}
	n.Devices = append(n.Devices, d)
	if err := m.rollOut(ctx, io.Discard, &old, n, nil); err != nil {
		return d, "", err
	}
	return d, n.Profile(d, key.String(), x.DNS), nil
}

// RemoveDevice shuts a device out, at its gateway first: from there on it reaches nothing.
func (m *Manager) RemoveDevice(ctx context.Context, id, device string) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	return m.shutOut(ctx, id, func(d Device) bool { return d.ID == device })
}

func (m *Manager) shutOut(ctx context.Context, id string, which func(Device) bool) error {
	n, err := m.network(id)
	if err != nil {
		return err
	}
	gone := slices.DeleteFunc(slices.Clone(n.Devices), func(d Device) bool { return !which(d) })
	if len(gone) == 0 {
		return admin.NotFoundf("there is no such device")
	}
	for _, d := range gone {
		h, err := m.host(d.Gateway)
		if err == nil {
			// Not on trial: a server that puts the old state back would let the device in again.
			if err = admin.RemovePeer(ctx, h, n.Device, d.PublicKey); errors.Is(err, admin.ErrNotFound) {
				err = nil
			}
		}
		if err != nil {
			return fmt.Errorf("%s still lets %s in: %w", m.o.Servers.Name(d.Gateway), d.Name, err)
		}
	}
	next := clone(n)
	next.Devices = slices.DeleteFunc(next.Devices, which)
	// The others still know the way to its address: that follows, now or when it can.
	next.Stale = next.servers()
	if err := m.putNetwork(next); err != nil {
		return err
	}
	m.bringUp(ctx, next)
	return nil
}

func (m *Manager) expire(ctx context.Context) {
	now := m.now()
	late := func(d Device) bool { return !d.Expires.IsZero() && !now.Before(d.Expires) }
	for _, n := range m.State().Networks {
		if slices.ContainsFunc(n.Devices, late) {
			m.warn("shut an expired device out", m.shutOut(ctx, n.ID, late))
		}
	}
}

// catchUp gives members their configuration that did not get it yet.
func (m *Manager) catchUp(ctx context.Context) {
	for _, n := range m.State().Networks {
		switch {
		case len(n.Leaving) > 0:
			m.takeAway(ctx, n)
		case len(n.Stale) > 0:
			m.bringUp(ctx, n)
		}
	}
}

// bringUp tries every stale member for itself: one that is away does not hold up the others.
func (m *Manager) bringUp(ctx context.Context, n Network) {
	left := each(n.Stale, func(s string) error {
		if n.index(s) < 0 {
			return nil
		}
		_, err := m.safely(ctx, io.Discard, []change{n.join(s, m.o.Servers.Name, false)})
		m.warn("private network "+n.Name+" on "+m.o.Servers.Name(s), err)
		return err
	})
	n.Stale = slices.DeleteFunc(slices.Clone(n.Stale), func(s string) bool { return left[s] == nil })
	m.warn("save the connections", m.putNetwork(n))
}

// ---- Health ----------------------------------------------------------------------------------

// Link is what a member says about one it talks to.
type Link struct {
	From string `json:"from"`
	// To is a server or a device's ID.
	To string `json:"to"`
	// Seen is the last handshake; a link in use has one every three minutes.
	Seen     time.Time `json:"seen,omitzero"`
	Up       bool      `json:"up"`
	Received int64     `json:"receivedBytes"`
	Sent     int64     `json:"sentBytes"`
}

// Health is how a network does.
type Health struct {
	Links []Link `json:"links"`
	// Down are members that gave no answer, or whose interface is not there, and why.
	Down map[string]string `json:"down"`
}

const healthScript = `date +%s; wg show "$1" dump | tail -n +2 | cut -f1,3-`

// Health asks every member.
func (m *Manager) Health(ctx context.Context, id string) (Health, error) {
	n, err := m.network(id)
	if err != nil {
		return Health{}, err
	}
	return m.health(ctx, n), nil
}

func (m *Manager) health(ctx context.Context, n Network) Health {
	got := make(chan []Link, len(n.Members))
	errs := each(n.servers(), func(s string) error {
		h, err := m.host(s)
		if err != nil {
			return err
		}
		out, err := admin.Script(ctx, h, nil, healthScript, n.Device)
		if err == nil {
			got <- n.links(s, string(out))
		}
		return err
	})
	close(got)
	x := Health{Links: []Link{}, Down: map[string]string{}}
	for l := range got {
		x.Links = append(x.Links, l...)
	}
	slices.SortFunc(x.Links, func(a, b Link) int { return strings.Compare(a.From+" "+a.To, b.From+" "+b.To) })
	for s, err := range errs {
		x.Down[s] = err.Error()
	}
	return x
}

// links reads "wg show dump" of a member, without the preshared keys: public key, endpoint,
// allowed, handshake, received, sent, keepalive.
func (n Network) links(from, out string) []Link {
	first, rest, _ := strings.Cut(out, "\n")
	now, _ := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	l := []Link{}
	for x := range strings.Lines(rest) {
		f := strings.Split(strings.TrimRight(x, "\r\n"), "\t")
		if len(f) < 6 {
			continue
		}
		to := ""
		if i := slices.IndexFunc(n.Members, func(y Member) bool { return y.PublicKey == f[0] }); i >= 0 {
			to = n.Members[i].Server
		} else if i := slices.IndexFunc(n.Devices, func(d Device) bool { return d.PublicKey == f[0] }); i >= 0 {
			to = n.Devices[i].ID
		} else {
			continue
		}
		k := Link{From: from, To: to}
		at, _ := strconv.ParseInt(f[3], 10, 64)
		if at > 0 {
			k.Seen, k.Up = time.Unix(at, 0).UTC(), now-at < 190
		}
		k.Received, _ = strconv.ParseInt(f[4], 10, 64)
		k.Sent, _ = strconv.ParseInt(f[5], 10, 64)
		l = append(l, k)
	}
	return l
}

// report waits for the first handshakes and says which are missing: the servers are fine, but
// something between them, often a cloud's own firewall, drops the packets.
func (m *Manager) report(ctx context.Context, w io.Writer, n Network) {
	if len(n.Members) < 2 {
		return
	}
	say(w, "Waiting for the first handshakes…")
	missing := map[string]bool{}
	for end := time.Now().Add(m.settle); ; {
		clear(missing)
		for _, l := range m.health(ctx, n).Links {
			if n.index(l.To) >= 0 && !l.Up {
				a, b := m.o.Servers.Name(l.From), m.o.Servers.Name(l.To)
				missing[min(a, b)+" and "+max(a, b)] = true
			}
		}
		if len(missing) == 0 || time.Now().After(end) || ctx.Err() != nil {
			break
		}
		time.Sleep(min(2*time.Second, m.settle/2+time.Millisecond))
	}
	if len(missing) == 0 {
		say(w, "All of them talk to each other.")
		return
	}
	l := []string{}
	for x := range missing {
		l = append(l, x)
	}
	slices.Sort(l)
	say(w, "Set up, but no handshake yet between %s. Let UDP port %d through in the firewall before the servers (a cloud has its own).", strings.Join(l[:min(3, len(l))], ", "), n.Port)
}
