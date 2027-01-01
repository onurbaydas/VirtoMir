package connect

import (
	"bytes"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

func newGateway() NewGateway {
	return NewGateway{Name: "Ankara office", Server: "ssh-aaaaaaaa", Address: "203.0.113.5", Peer: "198.51.100.9",
		Ours: []string{"10.61.0.0/24"}, Theirs: []string{"192.168.50.0/24", "192.168.60.7"}}
}

func office(t *testing.T) Gateway {
	t.Helper()
	g, err := newGateway().gateway()
	if err != nil {
		t.Fatal(err)
	}
	g.ID = "0a1b2c3d"
	return g
}

func TestGatewayGolden(t *testing.T) {
	g := office(t)
	golden(t, "ipsec.conf", g.Config())
	golden(t, "ipsec.nft", g.Rules())
	golden(t, "ipsec.service", g.Unit())
	k := `a"b\c$d?e`
	golden(t, "ipsec-fortigate.txt", g.FortiGate(k))
	golden(t, "ipsec-mikrotik.txt", g.MikroTik(k))
	golden(t, "ipsec-mirror.conf", g.Mirror(k))
	g.Peer, g.PeerID = "", "branch.example.com"
	golden(t, "ipsec-calls.conf", g.Config())
	if strings.Contains(g.Unit(), "initiate") {
		t.Error("it calls a device without an address")
	}
}

func TestGatewayCheck(t *testing.T) {
	for what, f := range map[string]func(*NewGateway){
		"name":       func(x *NewGateway) { x.Name = "a\nb" },
		"server":     func(x *NewGateway) { x.Server = "x; id" },
		"address":    func(x *NewGateway) { x.Address = "203.0.113.5 }" },
		"peer":       func(x *NewGateway) { x.Peer = "a b" },
		"same":       func(x *NewGateway) { x.Peer = x.Address },
		"who":        func(x *NewGateway) { x.Peer = "" },
		"id":         func(x *NewGateway) { x.PeerID = "a\n}" },
		"short key":  func(x *NewGateway) { x.Key = "1234567" },
		"key":        func(x *NewGateway) { x.Key = "12345678\n" },
		"none":       func(x *NewGateway) { x.Theirs = nil },
		"everything": func(x *NewGateway) { x.Theirs = []string{"0.0.0.0/0"} },
		"six":        func(x *NewGateway) { x.Theirs = []string{"fd00::/64"} },
		"both sides": func(x *NewGateway) { x.Theirs = []string{"10.61.0.128/25"} },
		"twice":      func(x *NewGateway) { x.Theirs = []string{"192.168.0.0/16", "192.168.1.0/24"} },
		"itself":     func(x *NewGateway) { x.Theirs = []string{"198.51.100.0/24"} },
		"foreign id": func(x *NewGateway) { x.ID = "../../etc" },
	} {
		x := newGateway()
		f(&x)
		if x.Check() == nil {
			t.Errorf("%s was taken", what)
		}
	}
}

func TestGatewayClash(t *testing.T) {
	g := office(t)
	f := Facts{Addresses: []string{"203.0.113.5"}, Routes: []Route{{Network: netip.MustParsePrefix("10.61.0.0/24"), Device: "eth1", Direct: true}}}
	if err := g.clash(f, nil); err != nil {
		t.Error(err)
	}
	with := func(r string) Facts {
		return Facts{Routes: append([]Route{{Network: netip.MustParsePrefix(r), Device: "eth2"}}, f.Routes...)}
	}
	o := g
	o.ID = "11111111"
	p := o
	p.Peer = "198.51.100.10"
	q := o
	q.Theirs = []netip.Prefix{netip.MustParsePrefix("172.20.0.0/16")}
	for what, err := range map[string]error{
		"own route": g.clash(with("192.168.0.0/16"), nil), "own address": g.clash(Facts{Addresses: []string{"192.168.50.3"}, Routes: f.Routes}, nil),
		"not reached": g.clash(Facts{}, nil), "same networks": g.clash(f, []Gateway{p}), "same device": g.clash(f, []Gateway{q}),
	} {
		if err == nil {
			t.Errorf("%s was taken", what)
		}
	}
	if err := g.clash(f, []Gateway{g}); err != nil {
		t.Errorf("with itself: %v", err)
	}
}

func TestGatewayLife(t *testing.T) {
	a := "ssh-aaaaaaaa"
	f := fakes{a: {}}
	m, ctx := manager(t, f), t.Context()
	x := newGateway()
	x.Ours, x.Key = []string{"192.0.2.0/24"}, "a secret of theirs"
	g, err := m.SaveGateway(ctx, x, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	in := f[a].in[0]
	if !strings.HasPrefix(in, "YSBzZWNyZXQgb2YgdGhlaXJz\n# Ankara office") || strings.Count(in, "\n@@\n") != 3 || strings.Contains(in, x.Key) {
		t.Errorf("%s", in)
	}
	x.ID, x.Key, x.Theirs = g.ID, "", []string{"192.168.50.0/24"}
	if _, err := m.SaveGateway(ctx, x, io.Discard); err != nil {
		t.Fatal(err)
	}
	if st := m.State().Gateways; len(st) != 1 || len(st[0].Theirs) != 1 || !strings.HasPrefix(f[a].in[1], "\n# Ankara") {
		t.Errorf("%+v", st)
	}
	f[a].broken = "try"
	x.Name = "Other"
	if _, err := m.SaveGateway(ctx, x, io.Discard); err == nil || m.State().Gateways[0].Name != "Ankara office" {
		t.Error("a change that failed was kept")
	}
	if err := m.DeleteGateway(ctx, g.ID, false, io.Discard); err == nil || len(m.State().Gateways) != 1 {
		t.Error("forgotten while the server still has it")
	}
	if err := m.DeleteGateway(ctx, g.ID, true, io.Discard); err != nil || len(m.State().Gateways) != 0 {
		t.Error(err)
	}
}

func TestReadSAs(t *testing.T) {
	st := readSAs("vms0a1b2c3d: #1, ESTABLISHED, IKEv2, 5f i* 9a r\n  local  '203.0.113.5' @ 203.0.113.5[4500]\n" +
		"  vms0a1b2c3d-1: #1, reqid 1, INSTALLED, TUNNEL-in-UDP, ESP:AES_GCM_16-256\n    installed 20s ago, rekeying in 3300s, expires in 3940s\n" +
		"    in  c1a2b3c4,    840 bytes,    10 packets,     5s ago\n    out c9f8e7d6,   1680 bytes,    20 packets\n" +
		"  vms0a1b2c3d-1: #3, reqid 1, INSTALLED, TUNNEL-in-UDP, ESP:AES_GCM_16-256\n  vms0a1b2c3d-2: #2, reqid 2, REKEYING, TUNNEL\n")
	if st.Up != 1 || st.ReceivedBytes != 840 || st.SentBytes != 1680 {
		t.Errorf("%+v", st)
	}
	if w := why("received AUTHENTICATION_FAILED notify error\nestablishing x\nreceived NO_PROPOSAL_CHOSEN notify error\nfine"); w.What != "encryption" {
		t.Errorf("%+v", w)
	}
	if k := newPSK(); len(k) != 32 || k == newPSK() {
		t.Error(k)
	}
}

type podServers map[string]podHost

func (p podServers) Host(id string) (admin.Host, error) { return p[id], nil }
func (podServers) Name(id string) string                { return id }

// TestLiveGateway joins two podman containers with systemd, strongSwan and nftables:
// VIRTOMIR_LIVE_GATEWAY="<container> <container>". The second plays the device of somebody else.
func TestLiveGateway(t *testing.T) {
	names := strings.Fields(os.Getenv("VIRTOMIR_LIVE_GATEWAY"))
	if len(names) != 2 {
		t.Skip("VIRTOMIR_LIVE_GATEWAY is not set")
	}
	a, b, ctx := podHost{names[0]}, podHost{names[1]}, t.Context()
	do := func(h podHost, script string, args ...string) string {
		t.Helper()
		out, err := admin.Script(ctx, h, nil, `export PATH="$PATH:/usr/sbin"; `+script, args...)
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.TrimSpace(string(out))
	}
	ip := func(h podHost) string { return do(h, `ip -4 -br addr show eth0 | awk '{print $3}' | cut -d/ -f1`) }
	lan := `ip link del lan 2>/dev/null; ip link add lan type dummy; ip addr add "$1" dev lan; ip link set lan up`
	do(a, lan, "10.61.0.1/24")
	do(b, lan, "10.62.0.1/24")
	for _, h := range []podHost{a, b} { // what an earlier run left
		do(h, `rm -f /etc/swanctl/conf.d/other.conf /etc/strongswan/swanctl/conf.d/other.conf; systemctl stop strongswan 2>/dev/null; true`)
	}
	// What hides everything behind the server's address must not touch the tunnel.
	do(a, `nft delete table ip hide 2>/dev/null; nft 'add table ip hide; add chain ip hide post { type nat hook postrouting priority 100; }; add rule ip hide post oifname "eth0" masquerade'`)
	m, err := Open("", Options{Servers: podServers{"ssh-aaaaaaaa": a}})
	if err != nil {
		t.Fatal(err)
	}
	x := NewGateway{Name: "Other office", Server: "ssh-aaaaaaaa", Address: ip(a), Peer: ip(b), Ours: []string{"10.61.0.0/24"}, Theirs: []string{"10.62.0.0/24"}}
	var said bytes.Buffer
	save := func() Gateway {
		t.Helper()
		g, err := m.SaveGateway(ctx, x, &said)
		if err != nil {
			t.Fatalf("%v\n%s", err, said.String())
		}
		return g
	}
	g := save()
	x.ID = g.ID
	state := func(want string) GatewayState {
		t.Helper()
		st, err := m.GatewayUp(ctx, g.ID, true)
		if err != nil || st.What != want || (want == "") != (st.Up == st.Of) {
			t.Errorf("%+v, want %q (%v)", st, want, err)
		}
		return st
	}
	state("silent") // nobody is there yet
	side, err := m.GatewayOtherSide(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	mirror := func(conf string) {
		t.Helper()
		if _, err := admin.Script(ctx, b, []byte(conf), swanBase+`cat >"$b/conf.d/other.conf"; systemctl restart strongswan`); err != nil {
			t.Fatal(err)
		}
	}
	mirror(side.Texts["strongswan"])
	do(a, `swanctl --terminate --ike "$1" --force >/dev/null 2>&1; true`, g.name())
	state("")
	ping := func(h podHost, from, to string) bool {
		return exec.Command("podman", "exec", h.name, "ping", "-c", "2", "-W", "2", "-I", from, to).Run() == nil
	}
	if !ping(a, "10.61.0.1", "10.62.0.1") || !ping(b, "10.62.0.1", "10.61.0.1") {
		t.Error("nothing gets through")
	}
	if st := state(""); st.ReceivedBytes == 0 || st.SentBytes == 0 {
		t.Errorf("%+v", st)
	}
	if n := do(a, `nft list chain ip "$1" keep; conntrack -L 2>/dev/null; true`, g.name()); !strings.Contains(n, "snat to ip saddr") {
		t.Error(n)
	}
	// Restarting the service brings all of it back.
	do(a, `systemctl restart strongswan; sleep 4`)
	if !ping(a, "10.61.0.1", "10.62.0.1") {
		t.Error("not after a restart of strongSwan")
	}
	// Somebody who only claims to be in the other network.
	do(b, `systemctl stop strongswan; ip route replace 10.61.0.0/24 via "$1" dev eth0`, ip(a))
	if ping(b, "10.62.0.1", "10.61.0.1") {
		t.Error("packets outside the tunnel get in")
	}
	do(b, `ip route del 10.61.0.0/24`)
	// Another key on one side only.
	mirror(side.Texts["strongswan"])
	x.Key = "another key 12345"
	save()
	state("key")
	x.Key = side.Key
	save()
	state("")
	// A device that calls, and then one that calls itself something else.
	x.Peer, x.PeerID = "", "branch.example.com"
	g = save()
	calls := func(as string) {
		t.Helper()
		o := g
		o.PeerID = as
		mirror(o.Mirror(side.Key))
		do(b, `swanctl --initiate --child "$1-1" --timeout 5 >/dev/null 2>&1; true`, g.name())
	}
	calls("branch.example.com")
	state("")
	calls("somebody.example.com")
	do(a, `swanctl --terminate --ike "$1" --force >/dev/null 2>&1; true`, g.name())
	do(b, `swanctl --initiate --child "$1-1" --timeout 5 >/dev/null 2>&1; true`, g.name())
	state("name")
	x.Peer, x.PeerID = ip(b), ""
	g = save()
	mirror(side.Texts["strongswan"])
	x.Key, x.Theirs = "", []string{"10.62.0.0/25"}
	save()
	if st, err := m.GatewayUp(ctx, g.ID, true); err != nil {
		t.Error(err)
	} else {
		t.Logf("other networks: %+v", st)
	}
	if err := m.DeleteGateway(ctx, g.ID, false, &said); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if left := do(a, `find /etc -name '*virtomir*'"$1"'*' 2>/dev/null; nft list tables | grep "$1"; swanctl --list-conns 2>/dev/null | grep "$1"; ip xfrm policy | grep 10.62; true`, g.ID); left != "" {
		t.Errorf("left: %s", left)
	}
	do(a, `nft delete table ip hide`)
}
