package connect

// Tunnels to firewalls and routers of others: IPsec with IKEv2 and a shared key, which every
// maker's devices speak. strongSwan does the work, from the distribution's packages. The key is
// on the server only; the settings for the other side are written from it when somebody asks.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// Gateway is a tunnel from a server to a device that is not one of ours.
type Gateway struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Server string `json:"server"`
	// Address is how the device reaches the server; the server calls itself that too.
	Address string `json:"address"`
	// Peer is the device's address; empty: it has none that stays and calls us.
	Peer string `json:"peer,omitempty"`
	// PeerID is what the device calls itself; empty: its address.
	PeerID  string         `json:"peerId,omitempty"`
	Ours    []netip.Prefix `json:"ours"`
	Theirs  []netip.Prefix `json:"theirs"`
	Changed time.Time      `json:"changed,omitzero"`
}

// NewGateway is one to save.
type NewGateway struct {
	ID      string   `json:"id,omitempty"` // empty: a new one
	Name    string   `json:"name"`
	Server  string   `json:"server"`
	Address string   `json:"address"`
	Peer    string   `json:"peer"`
	PeerID  string   `json:"peerId"`
	Ours    []string `json:"ours"`
	Theirs  []string `json:"theirs"`
	// Key is the shared key; empty: the one it has, or a new one of ours.
	Key string `json:"key,omitempty"`
}

// maxPairs: each network of ours with each of theirs is a tunnel of its own, since many devices take no lists.
const maxPairs = 32

// Check says what is wrong with it without asking a server.
func (x NewGateway) Check() error { _, err := x.gateway(); return err }

func (x NewGateway) gateway() (Gateway, error) {
	g := Gateway{ID: x.ID, Name: strings.TrimSpace(x.Name), Server: x.Server, Address: strings.TrimSpace(x.Address), Peer: strings.TrimSpace(x.Peer), PeerID: strings.TrimSpace(x.PeerID)}
	if g.ID != "" && !idRE.MatchString(g.ID) {
		return g, admin.NotFoundf("there is no such tunnel")
	}
	if err := checkName(g.Name); err != nil {
		return g, err
	}
	if err := checkServer(g.Server); err != nil {
		return g, err
	}
	if err := checkHost(g.Address); err != nil {
		return g, err
	}
	for _, s := range []string{g.Peer, g.PeerID} {
		if s == "" {
			continue
		}
		if err := checkHost(s); err != nil {
			return g, err
		}
	}
	if g.Peer == "" && g.PeerID == "" {
		return g, admin.Invalidf("say what the other device calls itself, since it has no fixed address")
	}
	if g.Peer != "" && g.Peer == g.Address {
		return g, admin.Invalidf("both ends have the same address")
	}
	if x.Key != "" && (len(x.Key) < 8 || len(x.Key) > 128 || strings.ContainsFunc(x.Key, func(r rune) bool { return r < ' ' || r > '~' })) {
		return g, admin.Invalidf("the shared key has 8 to 128 letters, digits and signs, without accents")
	}
	var err error
	if g.Ours, err = networks(x.Ours); err != nil {
		return g, err
	}
	if g.Theirs, err = networks(x.Theirs); err != nil {
		return g, err
	}
	if len(g.Ours) == 0 || len(g.Theirs) == 0 {
		return g, admin.Invalidf("say which networks are on each side")
	}
	if len(g.Ours)*len(g.Theirs) > maxPairs {
		return g, admin.Invalidf("at most %d pairs of networks go through one tunnel: join small ones into a larger one", maxPairs)
	}
	peer, _ := netip.ParseAddr(g.Peer)
	for i, l := range [][]netip.Prefix{g.Ours, g.Theirs} {
		for j, p := range l {
			if !p.Addr().Is4() {
				return g, admin.Invalidf("%s: only IPv4 networks go through the tunnel", p)
			}
			if p.Bits() < 8 || p.Addr().IsLoopback() || p.Addr().IsMulticast() || p.Addr().IsLinkLocalUnicast() {
				return g, admin.Invalidf("%s is not a network to send through a tunnel", p)
			}
			if slices.ContainsFunc(l[:j], p.Overlaps) {
				return g, admin.Invalidf("%s is named twice", p)
			}
			if i == 1 && slices.ContainsFunc(g.Ours, p.Overlaps) {
				return g, admin.Refusedf("%s is on both sides; one of them has to change its addresses", p)
			}
			if i == 1 && peer.IsValid() && p.Contains(peer) {
				return g, admin.Refusedf("the device's own address %s is in %s: the tunnel would have to go through itself", peer, p)
			}
		}
	}
	return g, nil
}

func (g Gateway) name() string { return "vms" + g.ID }

func (g Gateway) peerID() string {
	if g.PeerID != "" {
		return g.PeerID
	}
	return g.Peer
}

// Strongest first; the last ones are what nearly every device has.
const (
	ikeOffers = "aes256gcm16-prfsha384-ecp384,aes256-sha256-ecp256,aes256-sha256-modp2048"
	espOffers = "aes256gcm16-ecp384,aes256-sha256-ecp256,aes256-sha256-modp2048"
	// pskPlace is where the server puts the key, which is never part of what is written here.
	pskPlace = "@KEY@"
)

// Config is what strongSwan reads.
func (g Gateway) Config() string {
	b := &strings.Builder{}
	n, peer, close := g.name(), g.Peer, "trap"
	if peer == "" {
		peer, close = "%any", "none"
	}
	fmt.Fprintf(b, "# %s: written by VirtoMir, which writes it again when it changes\nconnections {\n  %s {\n    version = 2\n    remote_addrs = %s\n    proposals = %s\n", label(g.Name), n, peer, ikeOffers)
	// Everything in UDP: one port to open, and it passes NAT.
	b.WriteString("    encap = yes\n    mobike = no\n    dpd_delay = 30s\n    keyingtries = 0\n    unique = replace\n")
	fmt.Fprintf(b, "    local {\n      auth = psk\n      id = %s\n    }\n    remote {\n      auth = psk\n      id = %s\n    }\n    children {\n", g.Address, g.peerID())
	for i, p := range g.pairs() {
		fmt.Fprintf(b, "      %s-%d {\n        local_ts = %s\n        remote_ts = %s\n        esp_proposals = %s\n", n, i+1, p[0], p[1], espOffers)
		if g.Peer != "" {
			b.WriteString("        start_action = trap\n        dpd_action = restart\n")
		} else {
			b.WriteString("        dpd_action = clear\n")
		}
		fmt.Fprintf(b, "        close_action = %s\n      }\n", close)
	}
	fmt.Fprintf(b, "    }\n  }\n}\nsecrets {\n  ike-%s {\n    id-1 = %s\n    id-2 = %s\n    secret = %s\n  }\n}\n", n, g.Address, g.peerID(), pskPlace)
	return b.String()
}

func (g Gateway) pairs() [][2]netip.Prefix {
	out := [][2]netip.Prefix{}
	for _, a := range g.Ours {
		for _, b := range g.Theirs {
			out = append(out, [2]netip.Prefix{a, b})
		}
	}
	return out
}

// Rules are for nftables. Packets that claim to come from the other side but did not come
// through the tunnel are dropped; what goes into it keeps its address, whatever NAT the server
// does else; and large packets are made to fit.
func (g Gateway) Rules() string {
	ours, theirs := strings.Join(texts(g.Ours), ", "), strings.Join(texts(g.Theirs), ", ")
	out, in := "ip saddr { "+ours+" } ip daddr { "+theirs+" }", "ip saddr { "+theirs+" } ip daddr { "+ours+" }"
	const fit = " tcp flags & (syn|rst) == syn tcp option maxseg size > 1360 tcp option maxseg size set 1360\n"
	t := "table ip " + g.name()
	return t + "\ndelete " + t + "\n" + t + " {\n" +
		"  chain pretend {\n    type filter hook prerouting priority -300;\n    ip saddr { " + theirs + " } meta ipsec missing drop\n  }\n" +
		"  chain keep {\n    type nat hook postrouting priority 90;\n    " + out + " snat to ip saddr\n  }\n" +
		"  chain pass {\n    type filter hook forward priority -150;\n    " + out + fit + "    " + in + fit + "  }\n" +
		"  chain own {\n    type filter hook output priority -150;\n    " + out + fit + "  }\n}\n"
}

// Unit puts the rules in place after every start, and calls the other side.
func (g Gateway) Unit() string {
	b := &strings.Builder{}
	n := g.name()
	fmt.Fprintf(b, "# Written by VirtoMir\n[Unit]\nDescription=IPsec tunnel %s\nWants=strongswan.service\nAfter=strongswan.service nftables.service firewalld.service\nPartOf=strongswan.service nftables.service\n\n[Service]\nType=oneshot\nRemainAfterExit=yes\n", label(g.Name))
	fmt.Fprintf(b, "ExecStart=/usr/bin/env nft -f %s\n", g.rulesFile())
	if slices.ContainsFunc(g.Ours, func(p netip.Prefix) bool { return !p.IsSingleIP() }) {
		b.WriteString("ExecStart=/bin/sh -c 'grep -q 1 /proc/sys/net/ipv4/ip_forward || sysctl -q -w net.ipv4.ip_forward=1'\n")
	}
	if g.Peer != "" {
		for i := range g.pairs() {
			// It goes on trying after the second.
			fmt.Fprintf(b, "ExecStart=-/usr/bin/env swanctl --initiate --child %s-%d --timeout 1\n", n, i+1)
		}
	}
	fmt.Fprintf(b, "ExecStop=-/usr/bin/env nft delete table ip %s\n\n[Install]\nWantedBy=multi-user.target strongswan.service\n", n)
	return b.String()
}

func (g Gateway) rulesFile() string { return "/etc/virtomir-ipsec-" + g.ID + ".nft" }
func (g Gateway) unitName() string  { return "virtomir-ipsec-" + g.ID + ".service" }

// ---- On the server ---------------------------------------------------------------------------

var swanDirs = []string{"/etc/strongswan/swanctl", "/etc/swanctl"}

// swanBase finds where this distribution keeps it: $b.
const swanBase = `b=; for x in /etc/strongswan/swanctl /etc/swanctl; do [ ! -d "$x/conf.d" ] || { b=$x; break; }; done
[ -n "$b" ] && command -v swanctl >/dev/null 2>&1 || { echo "strongSwan (swanctl) is not installed on this server." >&2; exit 1; }
`

// tunnelsReady refuses servers where this cannot work, before anything is changed.
const tunnelsReady = `[ -d /run/systemd/system ] || { echo "This needs a server with systemd." >&2; exit 1; }
if ! systemctl is-active -q strongswan && [ -n "$(ss -Huln 'sport = :500' 2>/dev/null)" ]; then echo "Another IPsec service uses port 500 on this server already; stop it first." >&2; exit 1; fi`

// gatewayScript puts a tunnel in place: $1 its id, $2 its name there; the input is the key in
// base64 (or an empty line: the one it has), the configuration, the rules and the unit.
const gatewayScript = swanBase + `umask 077; f=$b/conf.d/virtomir-$1.conf; r=/etc/virtomir-ipsec-$1.nft; u=virtomir-ipsec-$1.service
IFS= read -r key
[ -n "$key" ] || key=$(sed -n 's/^ *secret = 0s//p' "$f" 2>/dev/null)
[ -n "$key" ] || { echo "The shared key of this tunnel is gone: enter it once more." >&2; exit 1; }
part() { while IFS= read -r l; do [ "$l" != @@ ] || return 0; case $l in *"secret = ` + pskPlace + `") printf '    secret = 0s%s\n' "$key" ;; *) printf '%s\n' "$l" ;; esac; done; }
part >"$f.new" && mv -f "$f.new" "$f" && part >"$r" && part >"/etc/systemd/system/$u" && chmod 644 "/etc/systemd/system/$u" || exit 1
nft -c -f "$r" || exit 1
systemctl daemon-reload; systemctl enable strongswan "$u" >/dev/null 2>&1
if systemctl is-active -q strongswan; then
  swanctl --terminate --ike "$2" --force --timeout 5 >/dev/null 2>&1
  o=$(swanctl --load-all --noprompt 2>&1) || { printf '%s\n' "$o" | grep -v '^plugin ' >&2; exit 1; }
else systemctl start strongswan || { journalctl -u strongswan -n 5 --no-pager -o cat; exit 1; }; fi
systemctl restart "$u" || { journalctl -u "$u" -n 5 --no-pager -o cat; exit 1; }
openport 500/udp 4500/udp || exit 1
shift 2; letin "$@"`

// letin opens the server's firewall for the networks of the other side, and shutout closes it.
const gatewayPorts = `letin() { for p; do if fwd; then firewall-cmd -q --permanent --zone=trusted --add-source="$p" && firewall-cmd -q --zone=trusted --add-source="$p" || return 1
elif ufwon; then ufw allow from "$p" >/dev/null && ufw route allow from "$p" >/dev/null && ufw route allow to "$p" >/dev/null || return 1; fi; done; }
shutout() { for p; do if fwd; then firewall-cmd -q --permanent --zone=trusted --remove-source="$p"; firewall-cmd -q --zone=trusted --remove-source="$p"
elif ufwon; then ufw delete allow from "$p" >/dev/null; ufw route delete allow from "$p" >/dev/null; ufw route delete allow to "$p" >/dev/null; fi; done; true; }
`

// gatewayOff takes one away: $1 id, $2 name there, $3 "last" when the ports close too, then the networks.
const gatewayOff = `u=virtomir-ipsec-$1.service
systemctl disable --now "$u" >/dev/null 2>&1; nft delete table ip "$2" 2>/dev/null
rm -f /etc/strongswan/swanctl/conf.d/virtomir-$1.conf /etc/swanctl/conf.d/virtomir-$1.conf "/etc/virtomir-ipsec-$1.nft" "/etc/systemd/system/$u"
systemctl daemon-reload
if systemctl is-active -q strongswan; then swanctl --load-all --noprompt >/dev/null 2>&1; swanctl --terminate --ike "$2" --force --timeout 5 >/dev/null 2>&1; fi
[ "$3" != last ] || closeport 500/udp 4500/udp
shift 3; shutout "$@"`

func (g Gateway) trial(what string) admin.Risky {
	paths := []string{g.rulesFile(), "/etc/systemd/system/" + g.unitName()}
	for _, d := range swanDirs {
		paths = append(paths, d+"/conf.d/virtomir-"+g.ID+".conf")
	}
	u := g.unitName()
	return admin.Risky{What: what, Firewall: true, Paths: paths,
		Before: `systemctl is-active -q ` + u + ` && echo tunnel=1; systemctl is-active -q strongswan && echo swan=1; true`,
		Restore: `tunnel=; swan=; . "$d/state"; systemctl daemon-reload; nft delete table ip ` + g.name() + `
if [ -n "$swan" ]; then swanctl --terminate --ike ` + g.name() + ` --force --timeout 5; swanctl --load-all --noprompt; else systemctl disable --now strongswan; fi
if [ -n "$tunnel" ]; then systemctl enable ` + u + `; systemctl restart ` + u + `; else systemctl disable ` + u + `; systemctl reset-failed ` + u + `; fi`}
}

// clash says why the networks cannot go through the tunnel from this server.
func (g Gateway) clash(f Facts, others []Gateway) error {
	for _, t := range g.Theirs {
		for _, r := range f.Routes {
			if r.Network.Overlaps(t) {
				return admin.Refusedf("this server reaches %s itself, by %s; %s cannot be behind the tunnel too", r.Network, r.Device, t)
			}
		}
		for _, a := range f.Addresses {
			if ip, err := netip.ParseAddr(a); err == nil && t.Contains(ip) {
				return admin.Refusedf("%s has the server's own address %s in it", t, a)
			}
		}
		for _, o := range others {
			if o.ID != g.ID && o.Server == g.Server && slices.ContainsFunc(o.Theirs, t.Overlaps) {
				return admin.Refusedf("%s goes through the tunnel %q already", t, o.Name)
			}
		}
	}
	for _, o := range others {
		if o.ID != g.ID && o.Server == g.Server && o.peerID() == g.peerID() {
			return admin.Refusedf("the tunnel %q goes to the same device: add the networks there", o.Name)
		}
	}
	for _, p := range g.Ours {
		if !slices.ContainsFunc(f.Routes, func(r Route) bool { return r.Network.Overlaps(p) }) && !slices.ContainsFunc(f.Addresses, func(a string) bool {
			ip, err := netip.ParseAddr(a)
			return err == nil && p.Contains(ip)
		}) {
			return admin.Refusedf("this server does not reach %s, so it cannot be its way into the tunnel", p)
		}
	}
	return nil
}

func (m *Manager) gateway(id string) (Gateway, error) {
	st := m.State()
	i := slices.IndexFunc(st.Gateways, func(g Gateway) bool { return g.ID == id })
	if i < 0 {
		return Gateway{}, admin.NotFoundf("there is no such tunnel")
	}
	return st.Gateways[i], nil
}

// SaveGateway makes a tunnel, or changes one.
func (m *Manager) SaveGateway(ctx context.Context, x NewGateway, w io.Writer) (Gateway, error) {
	g, err := x.gateway()
	if err != nil {
		return g, err
	}
	end, err := m.begin()
	if err != nil {
		return g, err
	}
	defer end()
	key := x.Key
	var old Gateway
	if g.ID == "" {
		g.ID = newID()
		if key == "" {
			key = newPSK()
		}
	} else if old, err = m.gateway(g.ID); err != nil {
		return g, err
	} else if old.Server != g.Server {
		return g, admin.Refusedf("a tunnel stays on its server: make a new one on the other")
	}
	h, err := m.host(g.Server)
	if err != nil {
		return g, err
	}
	f, err := m.Look(ctx, g.Server)
	if err != nil {
		return g, err
	}
	// The way through this very tunnel is no clash; strongSwan keeps its routes in a table of its own.
	f.Routes = slices.DeleteFunc(f.Routes, func(r Route) bool { return !r.Direct && slices.Contains(old.Theirs, r.Network) })
	if err := g.clash(f, m.State().Gateways); err != nil {
		return g, err
	}
	if _, err := admin.Script(ctx, h, nil, tunnelsReady); err != nil {
		return g, err
	}
	for _, p := range []string{"swanctl", "nft"} {
		if err := ensure(ctx, h, p, func() error {
			say(w, "Installing strongSwan on %s…", m.o.Servers.Name(g.Server))
			return admin.Install(ctx, h, "strongswan", w)
		}); err != nil {
			return g, err
		}
	}
	say(w, "Setting up the tunnel on %s…", m.o.Servers.Name(g.Server))
	in := strings.Join([]string{base64.StdEncoding.EncodeToString([]byte(key)) + "\n" + g.Config(), g.Rules(), g.Unit(), ""}, "@@\n")
	gone := slices.DeleteFunc(slices.Clone(old.Theirs), func(p netip.Prefix) bool { return slices.Contains(g.Theirs, p) })
	apply := gatewayPorts + gatewayScript
	if len(gone) > 0 {
		apply += " || exit 1\nshutout " + strings.Join(texts(gone), " ") // networks that were read as such
	}
	if _, err := m.safely(ctx, w, []change{{server: g.Server, risky: g.trial("Tunnel " + label(g.Name)), in: []byte(in), apply: apply,
		args: append([]string{g.ID, g.name()}, texts(g.Theirs)...)}}); err != nil {
		return g, err
	}
	g.Changed = m.now().UTC()
	if err := m.update(func(s *State) {
		if i := slices.IndexFunc(s.Gateways, func(o Gateway) bool { return o.ID == g.ID }); i >= 0 {
			s.Gateways[i] = g
		} else {
			s.Gateways = append(s.Gateways, g)
		}
	}); err != nil {
		return g, err
	}
	if out, err := admin.Script(ctx, h, nil, `iptables -S FORWARD 2>/dev/null | grep -q '^-P FORWARD DROP' && echo drop; true`); err == nil && strings.TrimSpace(string(out)) == "drop" && !g.alone() {
		say(w, "The firewall of this server drops what it passes on (Docker does that): allow %s and %s in it.", strings.Join(texts(g.Ours), ", "), strings.Join(texts(g.Theirs), ", "))
	}
	say(w, "The tunnel is set up on this side. Now enter the settings on the other device.")
	return g, nil
}

// alone: nothing but the server itself is on our side.
func (g Gateway) alone() bool {
	return !slices.ContainsFunc(g.Ours, func(p netip.Prefix) bool { return !p.IsSingleIP() })
}

// DeleteGateway takes a tunnel away; force forgets it also where the server cannot be asked.
func (m *Manager) DeleteGateway(ctx context.Context, id string, force bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	g, err := m.gateway(id)
	if err != nil {
		return err
	}
	last := "last"
	if slices.ContainsFunc(m.State().Gateways, func(o Gateway) bool { return o.ID != id && o.Server == g.Server }) {
		last = ""
	}
	_, err = m.safely(ctx, w, []change{{server: g.Server, risky: g.trial("Delete the tunnel " + label(g.Name)), apply: gatewayPorts + gatewayOff,
		args: append([]string{g.ID, g.name(), last}, texts(g.Theirs)...)}})
	if err != nil {
		if !force {
			return err
		}
		say(w, "%s keeps its side: %v", m.o.Servers.Name(g.Server), err)
	}
	return m.update(func(s *State) {
		s.Gateways = slices.DeleteFunc(s.Gateways, func(o Gateway) bool { return o.ID == id })
	})
}

const pskLetters = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// newPSK makes a key that every device takes: letters and digits that are not mistaken for others.
func newPSK() string {
	b, out := make([]byte, 1), make([]byte, 0, 32)
	for len(out) < cap(out) {
		_, _ = rand.Read(b)
		if int(b[0]) < 256-256%len(pskLetters) {
			out = append(out, pskLetters[int(b[0])%len(pskLetters)])
		}
	}
	return string(out)
}

// ---- How it does -----------------------------------------------------------------------------

// GatewayState is what strongSwan says of a tunnel.
type GatewayState struct {
	// Up of Of pairs of networks are connected.
	Up            int   `json:"up"`
	Of            int   `json:"of"`
	ReceivedBytes int64 `json:"receivedBytes"`
	SentBytes     int64 `json:"sentBytes"`
	// Why it is not connected, as far as the log says; What is for programs.
	What string `json:"what,omitempty"`
	Why  string `json:"why,omitempty"`
}

const gatewayLook = `export PATH="$PATH:/usr/sbin"; echo @@sas; swanctl --list-sas --ike "$1" 2>/dev/null
# What went wrong before it was last set up says nothing about now.
at=$(systemctl show -p InactiveExitTimestamp --value "$2" 2>/dev/null)
echo @@log; journalctl -u strongswan --since "${at:-1 hour ago}" -n 300 --no-pager -o cat 2>/dev/null; true`

// GatewayUp asks the server how a tunnel does; try: call the other side first.
func (m *Manager) GatewayUp(ctx context.Context, id string, try bool) (GatewayState, error) {
	g, err := m.gateway(id)
	if err != nil {
		return GatewayState{}, err
	}
	h, err := m.host(g.Server)
	if err != nil {
		return GatewayState{}, err
	}
	said := ""
	if try && g.Peer != "" {
		for i := range g.pairs() {
			out, err := admin.Script(ctx, h, nil, `export PATH="$PATH:/usr/sbin"; swanctl --list-sas --child "$1" 2>/dev/null | grep -q INSTALLED || swanctl --initiate --child "$1" --timeout 8 2>&1; true`, g.name()+"-"+strconv.Itoa(i+1))
			if err != nil {
				return GatewayState{}, err
			}
			if said += string(out); why(string(out)).What != "" {
				break // the others fail the same way
			}
		}
	}
	out, err := admin.Script(ctx, h, nil, gatewayLook, g.name(), g.unitName())
	if err != nil {
		return GatewayState{}, err
	}
	s := admin.Sections(out)
	st := readSAs(s["sas"])
	st.Of = len(g.pairs())
	if st.Up < st.Of {
		w := why(said)
		if w.What == "" {
			w = why(s["log"])
		}
		switch {
		case w.What != "":
		case strings.Contains(s["sas"], "CONNECTING"):
			w = silent
		case g.Peer == "":
			w = reason{"", "waiting", "The other device has not called yet."}
		}
		st.What, st.Why = w.What, w.Why
	}
	return st, nil
}

var bytesRE = regexp.MustCompile(`^\s+(in|out)\s+\S+,\s+(\d+) bytes`)

func readSAs(out string) (st GatewayState) {
	seen := map[string]bool{} // during a renewal a pair is there twice
	for l := range strings.Lines(out) {
		if name, rest, ok := strings.Cut(strings.TrimSpace(l), ": #"); ok && strings.Contains(rest, "INSTALLED") && !seen[name] {
			seen[name] = true
			st.Up++
		}
		if x := bytesRE.FindStringSubmatch(l); x != nil {
			n, _ := strconv.ParseInt(x[2], 10, 64)
			if x[1] == "in" {
				st.ReceivedBytes += n
			} else {
				st.SentBytes += n
			}
		}
	}
	return st
}

type reason struct{ sign, What, Why string }

var silent = reason{"peer not responding", "silent", "The other device does not answer: its address, or UDP ports 500 and 4500 on the way."}

// reasons are what strongSwan writes when a tunnel does not come up, and what it means.
var reasons = []reason{
	{"no shared key found", "name", "The other device calls itself something else than what is entered here."},
	{"no matching peer config found", "name", "The other device calls itself something else than what is entered here."},
	{"constraint check failed", "name", "The other device calls itself something else than what is entered here."},
	{"MAC mismatched", "key", "The shared key is not the same on both sides."},
	{"AUTHENTICATION_FAILED", "key", "The other device refuses the sign-in: the shared key or the name differs."},
	{"NO_PROPOSAL_CHOSEN", "encryption", "The two sides have no encryption in common, or the other device has no tunnel for this address yet."},
	{"no acceptable proposal", "encryption", "The two sides have no encryption in common, or the other device has no tunnel for this address yet."},
	{"TS_UNACCEPTABLE", "networks", "The networks are not the same on both sides."},
	{"traffic selectors", "networks", "The networks are not the same on both sides."},
	silent,
	{"unable to resolve", "address", "The other device's name is not known to the name servers."},
}

// why finds the last thing that went wrong in a log.
func why(log string) reason {
	l := strings.Split(log, "\n")
	for i := len(l) - 1; i >= 0; i-- {
		for _, r := range reasons {
			if strings.Contains(l[i], r.sign) {
				return r
			}
		}
	}
	return reason{}
}

// ---- The other side --------------------------------------------------------------------------

// OtherSide is what to enter on the other device.
type OtherSide struct {
	Key string `json:"key"`
	// Texts are commands by kind of device: fortigate, mikrotik, strongswan.
	Texts map[string]string `json:"texts"`
}

// GatewayOtherSide writes the settings for the other device, with the key from the server.
func (m *Manager) GatewayOtherSide(ctx context.Context, id string) (OtherSide, error) {
	g, err := m.gateway(id)
	if err != nil {
		return OtherSide{}, err
	}
	h, err := m.host(g.Server)
	if err != nil {
		return OtherSide{}, err
	}
	out, err := admin.Script(ctx, h, nil, `sed -n 's/^ *secret = 0s//p' /etc/strongswan/swanctl/conf.d/virtomir-$1.conf /etc/swanctl/conf.d/virtomir-$1.conf 2>/dev/null; true`, g.ID)
	if err != nil {
		return OtherSide{}, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil || len(key) == 0 {
		return OtherSide{}, admin.Refusedf("the server has no key for this tunnel any more: change it and enter a key")
	}
	k := string(key)
	return OtherSide{Key: k, Texts: map[string]string{"fortigate": g.FortiGate(k), "mikrotik": g.MikroTik(k), "strongswan": g.Mirror(k)}}, nil
}

// quoted puts a value between double quotes for a device's command line.
func quoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, `?`, `\?`).Replace(s) + `"`
}

func fortiQuoted(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func mask(p netip.Prefix) string {
	m := ^uint32(0) << (32 - p.Bits())
	return fmt.Sprintf("%s %d.%d.%d.%d", p.Addr(), m>>24, m>>16&255, m>>8&255, m&255)
}

// short is a name of at most 15 letters, which is all FortiOS takes for an interface.
func (g Gateway) short() string { return "virtomir-" + g.ID[:5] }

// FortiGate writes commands for FortiOS. wan1 and internal are its usual names of interfaces.
func (g Gateway) FortiGate(key string) string {
	b, n := &strings.Builder{}, g.short()
	remote := "        set remote-gw " + g.Address + "\n"
	if _, err := netip.ParseAddr(g.Address); err != nil {
		remote = "        set type ddns\n        set remotegw-ddns " + fortiQuoted(g.Address) + "\n"
	}
	fmt.Fprintf(b, "# wan1: the interface to the Internet; internal: the one of your network. Change them to yours.\nconfig vpn ipsec phase1-interface\n    edit %q\n        set interface \"wan1\"\n        set ike-version 2\n        set peertype any\n        set net-device disable\n        set proposal aes256-sha256\n        set dhgrp 14\n        set nattraversal forced\n        set dpd on-idle\n", n)
	if g.PeerID != "" && g.PeerID != g.Peer {
		kind := "fqdn"
		if _, err := netip.ParseAddr(g.PeerID); err == nil {
			kind = "address"
		}
		fmt.Fprintf(b, "        set localid-type %s\n        set localid %s\n", kind, fortiQuoted(g.PeerID))
	}
	b.WriteString(remote)
	fmt.Fprintf(b, "        set psksecret %s\n    next\nend\nconfig vpn ipsec phase2-interface\n", fortiQuoted(key))
	for i, p := range g.pairs() {
		fmt.Fprintf(b, "    edit \"%s-%d\"\n        set phase1name %q\n        set proposal aes256-sha256\n        set dhgrp 14\n        set auto-negotiate enable\n        set src-subnet %s\n        set dst-subnet %s\n    next\n", n, i+1, n, mask(p[1]), mask(p[0]))
	}
	b.WriteString("end\nconfig router static\n")
	for _, p := range g.Ours {
		fmt.Fprintf(b, "    edit 0\n        set dst %s\n        set device %q\n    next\n", mask(p), n)
	}
	b.WriteString("end\nconfig firewall policy\n")
	for _, d := range [][3]string{{"out", "internal", n}, {"in", n, "internal"}} {
		fmt.Fprintf(b, "    edit 0\n        set name \"%s-%s\"\n        set srcintf %q\n        set dstintf %q\n        set srcaddr \"all\"\n        set dstaddr \"all\"\n        set action accept\n        set schedule \"always\"\n        set service \"ALL\"\n    next\n", n, d[0], d[1], d[2])
	}
	b.WriteString("end\n")
	return b.String()
}

// MikroTik writes commands for RouterOS 7 (and 6.45 and newer).
func (g Gateway) MikroTik(key string) string {
	b, n := &strings.Builder{}, g.short()
	fmt.Fprintf(b, "/ip ipsec profile add name=%s enc-algorithm=aes-256 hash-algorithm=sha256 dh-group=modp2048 nat-traversal=yes\n", n)
	fmt.Fprintf(b, "/ip ipsec proposal add name=%s enc-algorithms=aes-256-cbc auth-algorithms=sha256 pfs-group=modp2048\n", n)
	fmt.Fprintf(b, "/ip ipsec peer add name=%s address=%s exchange-mode=ike2 profile=%s\n", n, g.Address, n)
	id := func(s string) string {
		if _, err := netip.ParseAddr(s); err == nil {
			return "address:" + s
		}
		return "fqdn:" + s
	}
	fmt.Fprintf(b, "/ip ipsec identity add peer=%s auth-method=pre-shared-key my-id=%s remote-id=%s secret=%s\n", n, id(g.peerID()), id(g.Address), quoted(key))
	for _, p := range g.pairs() {
		fmt.Fprintf(b, "/ip ipsec policy add peer=%s tunnel=yes src-address=%s dst-address=%s proposal=%s level=unique\n", n, p[1], p[0], n)
	}
	b.WriteString("# Before the rule that hides your network behind the router's address:\n")
	for _, p := range g.pairs() {
		fmt.Fprintf(b, "/ip firewall nat add chain=srcnat action=accept src-address=%s dst-address=%s place-before=0 comment=%s\n", p[1], p[0], n)
	}
	for _, p := range g.pairs() {
		fmt.Fprintf(b, "/ip firewall filter add chain=forward action=accept src-address=%s dst-address=%s ipsec-policy=in,ipsec place-before=0 comment=%s\n", p[0], p[1], n)
	}
	return b.String()
}

// Mirror is strongSwan's configuration of the other end.
func (g Gateway) Mirror(key string) string {
	o := Gateway{ID: g.ID, Name: g.Name, Address: g.peerID(), Peer: g.Address, Ours: g.Theirs, Theirs: g.Ours}
	return strings.Replace(o.Config(), pskPlace, "0s"+base64.StdEncoding.EncodeToString([]byte(key)), 1)
}
