package connect

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

var write = flag.Bool("write", false, "write the golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *write {
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil || string(want) != got {
		t.Errorf("%s: %v\n%s", name, err, got)
	}
}

func key(c string) string { return strings.Repeat(c, 43) + "=" }

func addr(i int) netip.Addr { return netip.AddrFrom4([4]byte{10, 86, 0, byte(i)}) }

func sample() Network {
	return Network{ID: "0a1b2c3d", Name: "Office", Device: "vwg0a1b2c3d", CIDR: netip.MustParsePrefix("10.86.0.0/24"), Port: 51820,
		Members: []Member{
			{Server: "ssh-aaaaaaaa", Address: addr(1), Endpoint: "vpn.example.com", PublicKey: key("A")},
			{Server: "ssh-bbbbbbbb", Address: addr(2), PublicKey: key("B"), Networks: []netip.Prefix{netip.MustParsePrefix("192.168.7.0/24")}},
			{Server: "ssh-cccccccc", Address: addr(3), PublicKey: key("C")},
			{Server: "ssh-dddddddd", Address: addr(4), Endpoint: "2001:db8::4", PublicKey: key("D")},
		},
		Devices: []Device{{ID: "11111111", Name: "Phone", Address: addr(5), PublicKey: key("P"), Gateway: "ssh-aaaaaaaa", Full: true}}}
}

func names(id string) string { return "srv\n" + id }

func TestGoldenConfigs(t *testing.T) {
	n := sample()
	golden(t, "wg-relay.conf", n.Config("ssh-aaaaaaaa", names))
	golden(t, "wg-nat.conf", n.Config("ssh-bbbbbbbb", names))
	golden(t, "wg-phone.conf", n.Profile(n.Devices[0], key("k"), "10.86.0.1"))
	p := full()
	golden(t, "nginx.conf", p.Nginx(true))
	golden(t, "nginx-first.conf", p.Nginx(false))
	p.Engine, p.PerSecond = "caddy", 0
	golden(t, "Caddyfile", p.Caddy())
	f := Proxy{ID: "0a1b2c3e", Server: "host", Engine: "nginx", Domains: []string{"app.example.com"}, HTTPS: "files", Certificate: "/etc/ssl/a.crt", Key: "/etc/ssl/a.key",
		Backends: []Backend{{Address: "fd00::5", Port: 8443, TLS: true}}, Forward: &ForwardAuth{URL: "http://127.0.0.1:9091/api/authz/auth-request", SignIn: "https://auth.example.com/", Headers: []string{"Remote-User"}}}
	if err := f.Check(); err != nil {
		t.Fatal(err)
	}
	golden(t, "nginx-forward.conf", f.Nginx(true))
	golden(t, "Caddyfile-forward", f.Caddy())
	golden(t, "tunnel.service", tun().Unit())
	golden(t, "tunnel.keys", tun().Authorized())
}

func full() Proxy {
	p := Proxy{ID: "0a1b2c3d", Server: "host", Engine: "nginx", Domains: []string{"Shop.example.com", "www.example.com"}, Backends: []Backend{{Address: "10.0.0.5", Port: 8080}, {Address: "web2", Port: 8080}},
		Balance: "least", Health: "/healthz", HTTPS: "auto", Email: "me@example.com", Remember: true, Headers: []Header{{"X-Frame-Options", "DENY"}, {"Content-Security-Policy", "default-src 'self'; img-src *"}},
		Users: []ProxyUser{{Name: "ali", Hash: "$6$saltsaltsalt$" + strings.Repeat("x", 86)}}, Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, MaxBodyMiB: 64, PerSecond: 20, Timeout: 60}
	if err := p.Check(); err != nil {
		panic(err)
	}
	return p
}

func tun() Tunnel {
	return Tunnel{ID: "0a1b2c3d", Relay: "host", Address: "vpn.example.com", SSHPort: 2222, Port: 22100, PublicKey: "ssh-ed25519 AAAA"}
}

// peers reads who gets what out of a configuration.
func peers(conf string) map[string][]netip.Prefix {
	out, k := map[string][]netip.Prefix{}, ""
	for l := range strings.Lines(conf) {
		a, b, _ := strings.Cut(strings.TrimSpace(l), " = ")
		switch a {
		case "PublicKey":
			k = b
		case "AllowedIPs":
			for p := range strings.SplitSeq(b, ", ") {
				out[k] = append(out[k], netip.MustParsePrefix(p))
			}
		}
	}
	return out
}

// TestEverybodyReachesEverybody walks packets through the written configurations as WireGuard
// would: to the peer that is allowed the address, which must allow the sender's in turn.
func TestEverybodyReachesEverybody(t *testing.T) {
	for _, hub := range []string{"", "ssh-aaaaaaaa"} {
		n := sample()
		n.Hub = hub
		if err := n.check(); err != nil {
			t.Fatal(err)
		}
		confs, byKey, home := map[string]map[string][]netip.Prefix{}, map[string]string{}, map[netip.Addr]string{}
		for _, m := range n.Members {
			confs[m.Server], byKey[m.PublicKey], home[m.Address] = peers(n.Config(m.Server, names)), m.Server, m.Server
		}
		confs["phone"], byKey[n.Devices[0].PublicKey], home[n.Devices[0].Address] = peers(n.Profile(n.Devices[0], "", "")), "phone", "phone"
		home[netip.MustParseAddr("192.168.7.9")] = "ssh-bbbbbbbb"
		keyOf := map[string]string{}
		for k, s := range byKey {
			keyOf[s] = k
		}
		allows := func(l []netip.Prefix, a netip.Addr) bool {
			return slices.ContainsFunc(l, func(p netip.Prefix) bool { return p.Contains(a) })
		}
		for src, from := range home {
			for dst, to := range home {
				at := from
				for hops := 0; at != to; hops++ {
					next := ""
					for k, l := range confs[at] {
						if allows(l, dst) {
							if next != "" {
								t.Fatalf("hub %q: %s has two ways to %s", hub, at, dst)
							}
							next = byKey[k]
						}
					}
					if next == "" || hops > 3 {
						t.Fatalf("hub %q: %s does not reach %s", hub, src, dst)
					}
					if !allows(confs[next][keyOf[at]], src) {
						t.Fatalf("hub %q: %s drops what %s sends to %s", hub, next, src, dst)
					}
					at = next
				}
			}
		}
	}
}

func TestFreeNetworkAndClash(t *testing.T) {
	ps := func(l ...string) (out []netip.Prefix) {
		for _, s := range l {
			out = append(out, netip.MustParsePrefix(s))
		}
		return
	}
	for want, used := range map[string][]netip.Prefix{"10.86.0.0/24": nil, "10.86.1.0/24": ps("10.86.0.128/25"), "172.31.0.0/24": ps("10.0.0.0/8"), "192.168.1.0/24": ps("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/24")} {
		if p, ok := FreeNetwork(used); !ok || p.String() != want {
			t.Errorf("%v: %s, want %s", used, p, want)
		}
	}
	if _, ok := FreeNetwork(ps("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")); ok {
		t.Error("a network where none is free")
	}
	n := sample()
	r := func(p, dev string) map[string]Facts {
		return map[string]Facts{"ssh-aaaaaaaa": {Routes: []Route{{Network: netip.MustParsePrefix(p), Device: dev}}}}
	}
	if n.clash(r("10.86.0.0/16", "eth0"), names) == nil || n.clash(r("192.168.7.0/24", "eth0"), names) == nil {
		t.Error("an overlap was not seen")
	}
	if err := n.clash(r("10.86.0.0/24", n.Device), names); err != nil {
		t.Errorf("its own route: %v", err)
	}
}

func TestFacts(t *testing.T) {
	f := parseFacts([]byte("@@addresses\n2: eth0    inet 192.168.1.5/24 brd 192.168.1.255 scope global eth0\n    inet 203.0.113.9/29 scope global eth1\n@@routes\ndefault via 192.168.1.1 dev eth0\n0.0.0.0/1 dev tun0\n192.168.1.0/24 dev eth0 proto kernel\nlocal 192.168.1.5 dev eth0 table local\n10.9.0.7 dev tun0\nunreachable 172.20.0.0/16\n@@tools\nnginx\n@@udp\n0.0.0.0:51820\n[::]:53\n@@tcp\n*:22\n"))
	if f.Private || f.Suggested != "203.0.113.9" || len(f.Addresses) != 2 || !slices.Equal(f.UDPPorts, []int{53, 51820}) || !slices.Equal(f.TCPPorts, []int{22}) || len(f.Tools) != 1 {
		t.Errorf("%+v", f)
	}
	if got := len(f.Routes); got != 3 || !f.Routes[0].Direct || f.Routes[1].Network.String() != "10.9.0.7/32" {
		t.Errorf("%+v", f.Routes)
	}
}

// evil are texts that would end a line, a string or a command.
var evil = []string{"a;id", "a\nb", "$(id)", "a`id`", "a b", "a'b", "a\"b", "a{b", "-oProxyCommand=id", "a#b", "../x", "a\\b", "a%b", "é;"}

func TestInjection(t *testing.T) {
	bad := func(what, s string, err error) {
		t.Helper()
		if !errors.Is(err, admin.ErrInvalid) && !errors.Is(err, admin.ErrNotFound) {
			t.Errorf("%s took %q: %v", what, s, err)
		}
	}
	for _, s := range evil {
		m := []NewMember{{Server: "host", Endpoint: "vpn.example.com"}}
		if s != "a b" {
			bad("network name", s, NewNetwork{Name: s, Members: m}.Check())
			bad("tunnel name", s, NewTunnel{Name: s, Relay: "host", Address: "a.b"}.check())
		}
		bad("endpoint", s, NewNetwork{Name: "x", Members: []NewMember{{Server: "host", Endpoint: s}}}.Check())
		bad("server", s, NewNetwork{Name: "x", Members: []NewMember{{Server: s, Endpoint: "a.b"}}}.Check())
		bad("range", s, NewNetwork{Name: "x", CIDR: s, Members: m}.Check())
		bad("shared network", s, NewNetwork{Name: "x", Members: []NewMember{{Server: "host", Endpoint: "a.b", Networks: []string{s}}}}.Check())
		bad("tunnel address", s, NewTunnel{Name: "x", Relay: "host", Address: s}.check())
		for what, f := range map[string]func(*Proxy){
			"id": func(p *Proxy) { p.ID = s }, "engine": func(p *Proxy) { p.Engine = s }, "domain": func(p *Proxy) { p.Domains = []string{s} },
			"backend": func(p *Proxy) { p.Backends[0].Address = s }, "machine": func(p *Proxy) { p.Backends[0].Machine = s }, "balance": func(p *Proxy) { p.Balance = s },
			"health": func(p *Proxy) { p.Health = "/" + s }, "mail": func(p *Proxy) { p.Email = s + "@b.c" }, "user": func(p *Proxy) { p.Users[0].Name = s },
			"header": func(p *Proxy) { p.Headers[0].Name = s }, "https": func(p *Proxy) { p.HTTPS = s },
			"certificate": func(p *Proxy) { p.HTTPS, p.Certificate, p.Key = "files", "/"+s, "/k" },
			"forward":     func(p *Proxy) { p.Users, p.Forward = nil, &ForwardAuth{URL: "http://" + s} },
			"sign-in": func(p *Proxy) {
				p.Users, p.Forward = nil, &ForwardAuth{URL: "http://a", SignIn: "http://a/" + s + "\""}
			},
			"copied": func(p *Proxy) { p.Users, p.Forward = nil, &ForwardAuth{URL: "http://a", Headers: []string{s}} },
		} {
			if what == "health" && s == "../x" || what == "health" && s == "-oProxyCommand=id" {
				continue
			}
			p := full()
			f(&p)
			bad(what, s, p.Check())
		}
	}
	for _, s := range []string{"a\"b", "a\nb", "$host", "{env.X}", "a\\", "a%b", "`"} {
		p := full()
		p.Headers[0].Value = s
		bad("header value", s, p.Check())
	}
	open := full()
	open.HTTPS = "none"
	bad("passwords in the clear", "", open.Check())
	if NewNetwork(NewNetwork{Name: "x", Members: []NewMember{{Server: "host"}}}).Check() == nil {
		t.Error("a network nobody can begin")
	}
	if strings.Count(sample().Config("ssh-bbbbbbbb", func(string) string { return "x\n[Peer]\nAllowedIPs = 0.0.0.0/0" }), "0.0.0.0/0\n") > 0 {
		t.Error("a server's name wrote a line")
	}
}

// fake is a server that remembers what it was asked. Scripts are told apart by what is in them.
type fake struct {
	mu     sync.Mutex
	log    []string
	in     []string
	broken string // fails scripts with this in them
}

func (f *fake) Carrier() []string { return nil }
func (f *fake) Do(_ context.Context, c admin.Cmd) (admin.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := c.Argv[2]
	what, out := "other", ""
	switch {
	case strings.Contains(s, `systemctl start --no-block virtomir-trial.service`):
		what = "end " + c.Argv[4]
	case strings.Contains(s, "restore.sh"):
		what = "try"
		b := string(c.In)
		f.in = append(f.in, b)
	case strings.Contains(s, "@@addresses"):
		what, out = "look", "@@addresses\n2: e inet 192.0.2.7/24 x\n@@routes\n10.86.0.0/24 dev eth9\n@@tools\n@@udp\n0.0.0.0:51820\n@@tcp\n0.0.0.0:22100\n"
	case strings.Contains(s, "wg genkey"):
		what, out = "key", key("K")+"\n"
	case strings.Contains(s, "command -v \"$1\" >/dev/null 2>&1 && echo yes"):
		out = "yes\n"
	case strings.Contains(s, "%{http_code}"):
		what, out = "ask", "200 0.012\n"
	case strings.Contains(s, "nginx -t"):
		what = "nginx " + c.Argv[7]
		f.in = append(f.in, string(c.In))
	case strings.Contains(s, "certbot certonly"):
		what = "certbot"
	case strings.Contains(s, "allowtcpforwarding"):
		what, out = "relay", "@@port\n2222\n@@keys\nssh-ed25519 AAAAC3Nz\nrubbish; id\n"
	case strings.Contains(s, "awk -v k="):
		what = "remove peer"
	}
	f.log = append(f.log, what)
	if f.broken != "" && strings.Contains(what, f.broken) {
		return admin.Result{Code: 1, Err: []byte("broken")}, nil
	}
	return admin.Result{Out: []byte(out)}, nil
}

type fakes map[string]*fake

func (f fakes) Host(id string) (admin.Host, error) {
	if h := f[id]; h != nil {
		return h, nil
	}
	return nil, admin.NotFoundf("no such server")
}
func (f fakes) Name(id string) string { return id }

func manager(t *testing.T, f fakes) *Manager {
	t.Helper()
	m, err := Open(filepath.Join(t.TempDir(), "c.json"), Options{Servers: f, Hash: func(p string) (string, error) { return "$6$saltsaltsalt$" + strings.Repeat("h", 86), nil }})
	if err != nil {
		t.Fatal(err)
	}
	m.settle = 0
	return m
}

func TestNetworkLife(t *testing.T) {
	a, b, c := "ssh-aaaaaaaa", "ssh-bbbbbbbb", "ssh-cccccccc"
	f := fakes{a: {}, b: {}, c: {}}
	m, ctx := manager(t, f), t.Context()
	n, err := m.CreateNetwork(ctx, NewNetwork{Name: "Office", Members: []NewMember{{Server: a, Endpoint: "192.0.2.7"}, {Server: b}}}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if n.CIDR.String() != "10.86.1.0/24" || n.Port != 51821 {
		t.Errorf("what was taken already: %s, port %d", n.CIDR, n.Port)
	}
	if !slices.Contains(f[a].log, "end keep") || !strings.Contains(f[a].in[0], keyPlace) {
		t.Errorf("%q", f[a].log)
	}
	if err := m.AddMember(ctx, n.ID, NewMember{Server: c}, io.Discard); err != nil {
		t.Fatal(err)
	}
	d, text, err := m.AddDevice(ctx, n.ID, NewDevice{Name: "Phone", Gateway: a, Days: 1})
	if err != nil || !strings.Contains(text, "PrivateKey = ") || !strings.Contains(text, "AllowedIPs = 10.86.1.0/24\n") {
		t.Fatalf("%v %s", err, text)
	}
	private := strings.TrimPrefix(strings.Split(text, "\n")[1], "PrivateKey = ")
	if s := m.State(); len(s.Networks[0].Devices) != 1 || strings.Contains(fmt.Sprint(s), private) || slices.ContainsFunc(f[a].in, func(x string) bool { return strings.Contains(x, private) }) {
		t.Error("the device's key was kept or sent")
	}
	if _, _, err := m.AddDevice(ctx, n.ID, NewDevice{Name: "x", Gateway: b}); !errors.Is(err, admin.ErrInvalid) {
		t.Errorf("a gateway nobody can call: %v", err)
	}
	// Its time is up; one server is away and gets the change later.
	m.now = func() time.Time { return d.Expires }
	f[c].broken = "try"
	m.tick(ctx)
	if s := m.State().Networks[0]; len(s.Devices) != 0 || !slices.Equal(s.Stale, []string{c}) || !slices.Contains(f[a].log, "remove peer") {
		t.Errorf("%+v %q", s, f[a].log)
	}
	f[c].broken = ""
	m.tick(ctx)
	if s := m.State().Networks[0]; len(s.Stale) != 0 {
		t.Errorf("still stale: %q", s.Stale)
	}
	// One that fails takes the change back on all.
	f[b].broken, f[a].log = "try", nil
	if err := m.RotateKey(ctx, n.ID, a, false, io.Discard); err == nil || !slices.Contains(f[a].log, "end undo") {
		t.Errorf("%v %q", err, f[a].log)
	}
	f[b].broken = ""
	if err := m.RemoveMember(ctx, n.ID, a, false, io.Discard); !errors.Is(err, admin.ErrRefused) {
		t.Errorf("without anybody to call: %v", err)
	}
	f[b].broken = "try"
	if err := m.DeleteNetwork(ctx, n.ID, false, io.Discard); err == nil || !slices.Equal(m.State().Networks[0].Leaving, []string{b}) {
		t.Errorf("%v %+v", err, m.State())
	}
	f[b].broken = ""
	m.tick(ctx)
	if len(m.State().Networks) != 0 {
		t.Error("it is still there")
	}
}

func TestProxyLife(t *testing.T) {
	f := fakes{"host": {}}
	m, ctx := manager(t, f), t.Context()
	at := "10.0.0.5"
	m.o.MachineAddress = func(string) (string, error) { return at, nil }
	p := full()
	p.ID, p.Users[0] = "", ProxyUser{Name: "ali", Password: "correct horse"}
	p.Backends = []Backend{{Machine: "11111111-2222-3333-4444-555555555555", Port: 80}}
	p, err := m.SaveProxy(ctx, p, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	h := f["host"]
	if i := slices.Index(h.log, "certbot"); i < 1 || h.log[i-1] != "nginx " || p.Last == nil || p.Last.Status != 200 {
		t.Errorf("%q %+v", h.log, p.Last)
	}
	if last := h.in[len(h.in)-1]; !strings.Contains(last, "@@users\nali:$6$") || strings.Contains(last, "correct") || p.Public().Users[0].Hash != "" {
		t.Error("the password's way")
	}
	p.Users[0] = ProxyUser{Name: "ali"} // as the UI sends it back
	if p, err = m.SaveProxy(ctx, p, false, io.Discard); err != nil || p.Users[0].Hash == "" {
		t.Errorf("the password that stays: %v", err)
	}
	other := full()
	other.ID, other.Users, other.PerSecond, other.Engine = "", nil, 0, "caddy"
	if _, err := m.SaveProxy(ctx, other, false, io.Discard); !errors.Is(err, admin.ErrRefused) {
		t.Errorf("two programs for one port: %v", err)
	}
	at = "10.0.0.6"
	m.tick(ctx)
	if got := m.State().Proxies[0].Backends[0].Address; got != at || !strings.Contains(h.in[len(h.in)-1], "server 10.0.0.6:80") {
		t.Errorf("the machine moved, the proxy did not: %s", got)
	}
	if err := m.DeleteProxy(ctx, p.ID, false); err != nil || h.log[len(h.log)-2] != "nginx off" {
		t.Errorf("%v %q", err, h.log)
	}
}

func TestTunnelLife(t *testing.T) {
	f := fakes{"host": {}}
	m, ctx := manager(t, f), t.Context()
	mine, _, _ := tunnelKey()
	x, script, err := m.CreateTunnel(ctx, NewTunnel{Name: "Branch", Relay: "host", Address: "vpn.example.com"}, mine+" me@'here")
	if err != nil {
		t.Fatal(err)
	}
	if x.Port != 22101 || x.SSHPort != 2222 || !strings.Contains(script, "\n[vpn.example.com]:2222 ssh-ed25519 AAAAC3Nz\n") || strings.Contains(script, "rubbish") || strings.Contains(script, "here'") {
		t.Errorf("%+v\n%s", x, script)
	}
	if out, err := shell(script); err != nil {
		t.Errorf("sh does not read the script: %v %s", err, out)
	}
	if err := m.DeleteTunnel(ctx, x.ID); err != nil || len(m.State().Tunnels) != 0 {
		t.Error(err)
	}
}

func shell(script string) ([]byte, error) {
	c := exec.Command("/bin/sh", "-n")
	c.Stdin = strings.NewReader(script)
	return c.CombinedOutput()
}

func TestScriptsAreShell(t *testing.T) {
	n := sample()
	up, down := n.forwardRules(true)
	for name, s := range map[string]string{"facts": factsScript, "key": makeKeyScript, "join": joinScript + joinPorts, "leave": leaveScript, "health": healthScript, "restore": n.trial("x").Restore,
		"up": up, "down": down, "nginx": nginxScript, "caddy": caddyScript, "certbot": certbotScript, "ask": askScript, "relay": relayScript, "open": openScript, "shut": shutTunnelScript} {
		if out, err := shell(s); err != nil {
			t.Errorf("%s: %s", name, out)
		}
	}
	if strings.Contains(up+down, "#") {
		t.Error("wg-quick ends a line at #")
	}
}

// TestNginxScriptRollsBack runs the real script with stand-ins for Nginx and systemd.
func TestNginxScriptRollsBack(t *testing.T) {
	dir := t.TempDir()
	bin, etc := filepath.Join(dir, "bin"), filepath.Join(dir, "etc/nginx")
	for _, d := range []string{bin, etc + "/conf.d", dir + "/www"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	site := etc + "/conf.d/virtomir-proxy-0a1b2c3d.conf"
	for name, s := range map[string]string{
		"nginx":      "#!/bin/sh\n[ \"$1\" != -t ] || ! grep -q broken " + site + " || { echo 'emerg: broken' >&2; exit 1; }\n[ \"$1\" != -T ] || echo '# configuration file " + site + ":'\n",
		"systemctl":  "#!/bin/sh\nexit 0\n",
		"getenforce": "#!/bin/sh\necho Disabled\n", "restorecon": "#!/bin/sh\n", "chgrp": "#!/bin/sh\n", "sleep": "#!/bin/sh\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.NewReplacer("/etc/nginx", etc, acmeRoot, dir+"/www/acme").Replace(nginxScript)
	run := func(in string, args ...string) (string, error) {
		c := exec.Command("/bin/sh", append([]string{"-c", script, "x"}, args...)...)
		c.Env, c.Stdin = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH")), strings.NewReader(in)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	name := "virtomir-proxy-0a1b2c3d"
	if out, err := run("good\n@@users\nali:x\n", "", "", name, ""); err != nil {
		t.Fatal(out)
	}
	is := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(site); string(b) != want {
			t.Errorf("%q, want %q", b, want)
		}
	}
	is("good\n")
	if out, err := run("broken\n", sum("good\n"), "", name, ""); err == nil || !strings.Contains(out, "emerg: broken") {
		t.Errorf("%v %s", err, out)
	}
	is("good\n")
	if b, _ := os.ReadFile(etc + "/" + name + ".users"); string(b) != "ali:x\n" {
		t.Errorf("the passwords did not come back: %q", b)
	}
	if out, err := run("mine\n", sum("older\n"), "", name, ""); err == nil || !strings.Contains(out, "by hand") {
		t.Errorf("%v %s", err, out)
	}
	is("good\n")
	if out, err := run("mine\n", sum("older\n"), "force", name, ""); err != nil {
		t.Error(out)
	}
	is("mine\n")
	if out, err := run("", sum("mine\n"), "", name, "off"); err != nil {
		t.Error(out)
	}
	if _, err := os.Stat(site); err == nil {
		t.Error("the site is still there")
	}
}

// TestTunnelKeyIsRestricted asks a real sshd, run without rights, what the key may do.
func TestTunnelKeyIsRestricted(t *testing.T) {
	sshd, err := exec.LookPath("sshd")
	if _, e := exec.LookPath("ssh"); err != nil || e != nil {
		t.Skip("no OpenSSH here")
	}
	dir := t.TempDir()
	put := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	port := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	_, hostKey, _ := tunnelKey()
	pub, private, _ := tunnelKey()
	x := tun()
	x.PublicKey, x.Port, x.SSHPort = pub, port(), port()
	conf := put("conf", "ListenAddress 127.0.0.1\nPort "+strconv.Itoa(x.SSHPort)+"\nHostKey "+put("host", hostKey)+"\nAuthorizedKeysFile "+put("keys", x.Authorized()+"\n")+"\nStrictModes no\nUsePAM no\nPidFile none\n")
	srv := exec.Command(sshd, "-D", "-e", "-f", conf)
	var log bytes.Buffer
	srv.Stderr = &log
	if err := srv.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { _ = srv.Process.Kill(); _ = srv.Wait() }()
	me, _ := user.Current()
	k := put("key", private)
	try := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "ssh", append([]string{"-F", "/dev/null", "-i", k, "-p", strconv.Itoa(x.SSHPort), "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "ExitOnForwardFailure=yes"}, append(args, me.Username+"@127.0.0.1")...)...).CombinedOutput()
		return string(out), err
	}
	up := false
	for range 50 {
		if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(x.SSHPort)); err == nil {
			c.Close()
			up = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !up {
		t.Skipf("sshd does not run without rights here: %s", log.String())
	}
	back := "-R127.0.0.1:" + strconv.Itoa(x.Port) + ":127.0.0.1:" + strconv.Itoa(x.SSHPort)
	ctx, cancel := context.WithCancel(t.Context())
	c := exec.CommandContext(ctx, "ssh", "-F", "/dev/null", "-i", k, "-p", strconv.Itoa(x.SSHPort), "-N", "-T", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "ExitOnForwardFailure=yes", back, me.Username+"@127.0.0.1")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ok := false
	for range 60 {
		if n, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(x.Port)); err == nil {
			b := make([]byte, 4)
			_ = n.SetReadDeadline(time.Now().Add(3 * time.Second))
			_, _ = io.ReadFull(n, b)
			n.Close()
			ok = string(b) == "SSH-"
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	_ = c.Wait()
	if !ok {
		t.Fatalf("the tunnel does not open: %s", log.String())
	}
	if out, err := try("-N", "-R127.0.0.1:"+strconv.Itoa(port())+":127.0.0.1:1"); err == nil || !strings.Contains(out, "forwarding failed") {
		t.Errorf("another port was opened: %v %s", err, out)
	}
	if out, err := try("-W", "127.0.0.1:"+strconv.Itoa(x.SSHPort)); err == nil || strings.Contains(out, "SSH-2.0-OpenSSH") || !strings.Contains(out, "prohibited") {
		t.Errorf("it calls others from there: %v %s", err, out)
	}
	if out, err := try("-T"); err == nil {
		t.Errorf("it runs commands: %s", out)
	}
}
