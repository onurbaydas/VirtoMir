package connect

// Services that are not websites (databases, mail, games, remote desktops) on one port of a
// server, shared by several machines behind it, or with spares that step in. HAProxy does the
// work as a service of its own, so one that the server has already stays as it is; Nginx takes
// what is UDP, and keepalived moves a shared address between two servers that do the same.

import (
	"context"
	"encoding/csv"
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

// Service is a TCP port with something behind it.
type Service struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Server   string    `json:"server"`
	Port     int       `json:"port"`
	Backends []Backend `json:"backends"`
	// Balance: round, least, address (the same client, the same back end), or spare: all go to
	// the first, the others step in when it does not answer.
	Balance string `json:"balance"`
	// Allow are the networks that may come in; empty: all.
	Allow []netip.Prefix `json:"allow,omitempty"`
	// Tell hands the client's address on with the PROXY protocol; the back end has to expect it.
	Tell bool `json:"tell,omitempty"`
	// Protocol is tcp or udp. Once: a question has one answer, as with DNS; a back end that gives none has failed.
	Protocol string `json:"protocol,omitempty"`
	Once     bool   `json:"once,omitempty"`
	// Partner is a second server with the same, and Address what the two share: clients go there.
	Partner string    `json:"partner,omitempty"`
	Address string    `json:"address,omitempty"`
	Changed time.Time `json:"changed,omitzero"`
}

// Check fills in what was left out and says what is wrong without asking a server.
func (s *Service) Check() error {
	if s.ID != "" && !idRE.MatchString(s.ID) {
		return admin.NotFoundf("there is no such service")
	}
	s.Name = strings.TrimSpace(s.Name)
	if err := checkName(s.Name); err != nil {
		return err
	}
	if err := checkServer(s.Server); err != nil {
		return err
	}
	if err := checkPort(s.Port); err != nil {
		return err
	}
	if s.Protocol == "tcp" {
		s.Protocol = ""
	}
	if s.Protocol != "" && s.Protocol != "udp" {
		return admin.Invalidf("the protocol is tcp or udp")
	}
	if s.Once = s.Once && s.udp(); s.Tell && s.udp() {
		return admin.Invalidf("with UDP the client's address cannot be told")
	}
	s.Address = strings.TrimSpace(s.Address)
	if (s.Partner == "") != (s.Address == "") {
		return admin.Invalidf("a second server and an address that the two share go together")
	}
	if s.Partner != "" {
		if err := checkServer(s.Partner); err != nil {
			return err
		}
		if s.Partner == s.Server {
			return admin.Invalidf("choose another server as the second one")
		}
		ip, err := netip.ParseAddr(s.Address)
		if err != nil || !ip.Is4() || ip.IsLoopback() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
			return admin.Invalidf("the shared address is a free IPv4 address of the network of both servers")
		}
		s.Address = ip.String()
	}
	if s.Balance == "" {
		s.Balance = "round"
	}
	if !slices.Contains([]string{"round", "least", "address", "spare"}, s.Balance) {
		return admin.Invalidf("the load is shared by round, least, address or spare")
	}
	if len(s.Backends) == 0 || len(s.Backends) > 64 {
		return admin.Invalidf("say what is behind it: 1 to 64 servers")
	}
	for i, b := range s.Backends {
		if b.TLS {
			return admin.Invalidf("connections are passed on as they are")
		}
		if err := checkPort(b.Port); err != nil {
			return err
		}
		if b.Machine != "" {
			if !uuidRE.MatchString(b.Machine) {
				return admin.Invalidf("choose a machine")
			}
		} else if err := checkHost(b.Address); err != nil {
			return err
		}
		if slices.ContainsFunc(s.Backends[:i], func(o Backend) bool {
			return o.Port == b.Port && o.Machine == b.Machine && (b.Machine != "" || o.Address == b.Address)
		}) {
			return admin.Invalidf("the same server is there twice")
		}
	}
	for i, p := range s.Allow {
		if !p.IsValid() {
			return admin.Invalidf("that is not a network like 192.168.1.0/24")
		}
		s.Allow[i] = p.Masked()
	}
	return nil
}

func (s Service) name() string { return "vm" + s.ID }

// on: this server has the service, as its first or as the one that takes over.
func (s Service) on(server string) bool { return s.Server == server || s.Partner == server }

func (s Service) udp() bool { return s.Protocol == "udp" }

func (s Service) portName() string {
	return strconv.Itoa(s.Port) + map[bool]string{true: "/udp", false: "/tcp"}[s.udp()]
}

// Float is an address that two servers share: one has it, the other takes it when the first is
// gone or its service does not run.
type Float struct {
	Address netip.Addr `json:"address"`
	// Router tells the pair from others in the same network.
	Router int         `json:"router"`
	Ends   [2]FloatEnd `json:"ends"`
}

// FloatEnd is one of the two servers.
type FloatEnd struct {
	Server string `json:"server"`
	// Own is its own address in the network of the shared one, which has Bits and is on Device.
	Own    netip.Addr `json:"own"`
	Bits   int        `json:"bits"`
	Device string     `json:"device"`
}

const (
	balanceFile = "/etc/virtomir-balance.cfg"
	balanceUnit = "virtomir-balance.service"
	balanceSock = "/run/virtomir-balance/stats.sock"
	udpFile     = "/etc/virtomir-balance-udp.conf"
	udpUnit     = "virtomir-balance-udp.service"
	floatFile   = "/etc/virtomir-vrrp.conf"
	floatUnit   = "virtomir-vrrp.service"
)

const written = "# Written by VirtoMir, which writes it again with every change.\n"

// balanceConfig is HAProxy's configuration for the TCP services of a server.
func balanceConfig(l []Service) string {
	b := &strings.Builder{}
	b.WriteString(written + "global\n  log /dev/log local0 notice\n  user haproxy\n  group haproxy\n\n" +
		"defaults\n  log global\n  mode tcp\n  timeout connect 5s\n  timeout client 1h\n  timeout server 1h\n  option clitcpka\n  option srvtcpka\n  option redispatch\n  retries 2\n\n" +
		"frontend stats\n  mode http\n  timeout client 10s\n  bind unix@" + balanceSock + " mode 600\n  stats enable\n  stats uri /\n")
	for _, s := range l {
		fmt.Fprintf(b, "\n# %s\nlisten %s\n  bind :::%d v4v6\n", label(s.Name), s.name(), s.Port)
		if len(s.Allow) > 0 {
			fmt.Fprintf(b, "  acl allowed src %s\n  tcp-request connection reject if !allowed\n", strings.Join(texts(s.Allow), " "))
		}
		fmt.Fprintf(b, "  balance %s\n", map[string]string{"round": "roundrobin", "least": "leastconn", "address": "source", "spare": "first"}[s.Balance])
		if s.Balance == "address" {
			b.WriteString("  hash-type consistent\n")
		}
		b.WriteString("  default-server check inter 3s fall 3 rise 2 on-marked-down shutdown-sessions init-addr last,libc,none\n")
		for i, x := range s.Backends {
			fmt.Fprintf(b, "  server s%d %s", i+1, hostPort(x.Address, x.Port))
			if s.Tell {
				b.WriteString(" send-proxy-v2")
			}
			if s.Balance == "spare" && i > 0 {
				b.WriteString(" backup")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// udpConfig is Nginx's for the UDP services, which HAProxy does not pass on. The server puts
// the path of the module in.
func udpConfig(l []Service) string {
	b := &strings.Builder{}
	b.WriteString(written + "load_module @stream@;\ndaemon off;\npid /run/virtomir-balance-udp.pid;\nerror_log stderr notice;\nworker_processes auto;\nevents {\n  worker_connections 8192;\n}\nstream {\n")
	for _, s := range l {
		// The zone is what its workers know together: whose turn it is, and who failed.
		fmt.Fprintf(b, "  # %s\n  upstream %s {\n    zone %[2]s 64k;\n", label(s.Name), s.name())
		switch s.Balance {
		case "least":
			b.WriteString("    least_conn;\n")
		case "address":
			b.WriteString("    hash $remote_addr consistent;\n")
		}
		for i, x := range s.Backends {
			spare := ""
			if s.Balance == "spare" && i > 0 {
				spare = " backup"
			}
			fmt.Fprintf(b, "    server %s max_fails=2 fail_timeout=10s%s;\n", hostPort(x.Address, x.Port), spare)
		}
		fmt.Fprintf(b, "  }\n  server {\n    listen %d udp reuseport;\n    listen [::]:%d udp reuseport;\n", s.Port, s.Port)
		for _, p := range s.Allow {
			fmt.Fprintf(b, "    allow %s;\n", p)
		}
		if len(s.Allow) > 0 {
			b.WriteString("    deny all;\n")
		}
		fmt.Fprintf(b, "    proxy_pass %s;\n", s.name())
		if s.Once {
			// Without an answer in time it counts as failed.
			b.WriteString("    proxy_responses 1;\n    proxy_timeout 3s;\n")
		} else {
			b.WriteString("    proxy_timeout 10m;\n")
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// floatConfig is keepalived's for the shared addresses of a server. Nobody takes an address
// back from who has it, since that would end connections for nothing.
func floatConfig(server string, l []Float, units []string) string {
	b := &strings.Builder{}
	b.WriteString(written + "global_defs {\n  enable_script_security\n  script_user root\n  vrrp_garp_master_refresh 60\n}\n")
	for i, u := range units {
		fmt.Fprintf(b, "vrrp_script serves%d {\n  script \"/usr/bin/systemctl is-active -q %s\"\n  interval 2\n  fall 2\n  rise 2\n}\n", i, u)
	}
	for _, f := range l {
		i := slices.IndexFunc(f.Ends[:], func(e FloatEnd) bool { return e.Server == server })
		me, other := f.Ends[i], f.Ends[1-i]
		fmt.Fprintf(b, "vrrp_instance virtomir%d {\n  state BACKUP\n  nopreempt\n  interface %s\n  virtual_router_id %d\n  priority %d\n  advert_int 1\n  unicast_src_ip %s\n  unicast_peer {\n    %s\n  }\n  virtual_ipaddress {\n    %s/%d\n  }\n  track_script {\n",
			f.Router, me.Device, f.Router, 150-50*i, me.Own, other.Own, f.Address, me.Bits)
		for i := range units {
			fmt.Fprintf(b, "    serves%d\n", i)
		}
		b.WriteString("  }\n}\n")
	}
	return b.String()
}

func unitText(what, start, check string, extra string) string {
	return "[Unit]\nDescription=" + what + " (VirtoMir)\nAfter=network-online.target\nWants=network-online.target\n\n[Service]\n" + extra +
		"ExecStart=/usr/bin/env " + start + "\nExecReload=/usr/bin/env " + check + "\nKillMode=mixed\nRestart=always\nRestartSec=2\nLimitNOFILE=65536\nProtectHome=yes\nProtectSystem=full\nNoNewPrivileges=yes\n\n[Install]\nWantedBy=multi-user.target\n"
}

// serves is all that a server needs for its services.
type serves struct {
	in           string
	ports, units []string
	peers        []string
}

// servesOn works it out for one server; the same services give the same text.
func servesOn(server string, all []Service, floats []Float) serves {
	var tcp, udp []Service
	r := serves{}
	for _, s := range all {
		if !s.on(server) {
			continue
		}
		r.ports = append(r.ports, s.portName())
		if s.udp() {
			udp = append(udp, s)
		} else {
			tcp = append(tcp, s)
		}
	}
	add := func(unit, file, conf, text string) {
		r.units = append(r.units, unit)
		r.in += "@@" + file + "\n" + conf + "@@/etc/systemd/system/" + unit + "\n" + text
	}
	if len(tcp) > 0 {
		add(balanceUnit, balanceFile, balanceConfig(tcp), unitText("Services shared by several machines", "haproxy -Ws -f "+balanceFile, "haproxy -c -q -f "+balanceFile+"\nExecReload=/bin/kill -USR2 $MAINPID",
			"Type=notify\nRuntimeDirectory=virtomir-balance\nRuntimeDirectoryMode=0700\nSuccessExitStatus=143\n"))
	}
	if len(udp) > 0 {
		add(udpUnit, udpFile, udpConfig(udp), unitText("UDP services shared by several machines", "nginx -c "+udpFile, "nginx -t -q -c "+udpFile+"\nExecReload=/bin/kill -HUP $MAINPID", ""))
	}
	here := slices.DeleteFunc(slices.Clone(floats), func(f Float) bool { return f.Ends[0].Server != server && f.Ends[1].Server != server })
	if len(here) > 0 {
		for _, f := range here {
			for _, e := range f.Ends {
				if p := e.Own.String(); e.Server != server && !slices.Contains(r.peers, p) {
					r.peers = append(r.peers, p)
				}
			}
		}
		add(floatUnit, floatFile, floatConfig(server, here, slices.Clone(r.units)), unitText("An address shared by two servers",
			"keepalived -n -l -P -f "+floatFile+" -p /run/virtomir-vrrp.pid -r /run/virtomir-vrrp-child.pid", "keepalived -t -f "+floatFile+"\nExecReload=/bin/kill -HUP $MAINPID", ""))
	}
	return r
}

// balanceScript puts it in place: $1 the ports it has now, $2 those it has no more, $3 the
// units it needs, $4 the servers it shares an address with, $5 those no more. The input are the files, each after a line with @@ and its path.
const balanceScript = `[ -z "$3" ] || [ -d /run/systemd/system ] || { echo "This needs a server with systemd." >&2; exit 1; }
vrrp() { if fwd; then firewall-cmd -q --permanent --$1-rich-rule="rule family=ipv4 source address=$2 protocol value=vrrp accept" && firewall-cmd -q --$1-rich-rule="rule family=ipv4 source address=$2 protocol value=vrrp accept"
elif ufwon; then if [ "$1" = add ]; then ufw allow proto vrrp from "$2" >/dev/null; else ufw delete allow proto vrrp from "$2" >/dev/null; fi; fi; }
for p in $2; do closeport "$p"; done
for p in $5; do vrrp remove "$p" 2>/dev/null; done
umask 022; t=/dev/null
while IFS= read -r l; do case $l in @@/etc/*) t=${l#@@}; : >"$t" || exit 1 ;; *) printf '%s\n' "$l" >>"$t" ;; esac; done
for p in $1; do openport "$p" || exit 1; done
for p in $4; do vrrp add "$p" || { echo "The firewall of this server does not let VRRP in, which the two servers need." >&2; exit 1; }; done
check() { o=$("$@" 2>&1) || { printf '%s\n' "$o" >&2; exit 1; }; }
for u in ` + floatUnit + ` ` + balanceUnit + ` ` + udpUnit + `; do
  case " $3 " in *" $u "*) continue ;; esac
  case $u in ` + balanceUnit + `) f=` + balanceFile + ` ;; ` + udpUnit + `) f=` + udpFile + ` ;; *) f=` + floatFile + ` ;; esac
  [ -e "$f" ] || continue
  systemctl disable --now "$u" >/dev/null 2>&1; rm -f "$f" "/etc/systemd/system/$u"
done
six=; [ ! -e /proc/net/if_inet6 ] || six=1
systemctl daemon-reload
for u in $3; do
  case $u in
  ` + balanceUnit + `) f=` + balanceFile + `; [ -n "$six" ] || sed -i 's/^  bind :::\([0-9]*\) v4v6$/  bind *:\1/' "$f"; check haproxy -c -f "$f" ;;
  ` + udpUnit + `) f=` + udpFile + `; [ -n "$six" ] || sed -i '/^    listen \[::\]:/d' "$f"
    m=; for x in /usr/lib/nginx/modules /usr/lib64/nginx/modules; do [ ! -e $x/ngx_stream_module.so ] || m=$x/ngx_stream_module.so; done
    if [ -n "$m" ]; then sed -i "s#@stream@#$m#" "$f"; else sed -i '/^load_module @stream@;$/d' "$f"; fi; check nginx -t -q -c "$f" ;;
  *) check keepalived -t -f ` + floatFile + ` ;;
  esac
  systemctl enable "$u" >/dev/null 2>&1
  if systemctl is-active -q "$u"; then systemctl reload "$u" || exit 1; else systemctl start "$u" || { journalctl -u "$u" -n 5 --no-pager -o cat; exit 1; }; fi
done
for p in $1; do
  case $p in */udp) k=-Huln ;; *) k=-Htln ;; esac
  i=0; until [ -n "$(ss $k "sport = :${p%/*}" 2>/dev/null)" ]; do i=$((i+1)); [ $i -lt 10 ] || { echo "Nothing listens on port $p after the change." >&2; exit 1; }; sleep 0.5; done
done; true`

func balanceTrial(what string) admin.Risky {
	r := admin.Risky{What: what, Firewall: true, Before: "true"}
	r.Restore = `. "$d/state"; systemctl daemon-reload`
	for i, x := range [][2]string{{balanceUnit, balanceFile}, {udpUnit, udpFile}, {floatUnit, floatFile}} {
		v := "was" + strconv.Itoa(i)
		r.Paths = append(r.Paths, x[1], "/etc/systemd/system/"+x[0])
		r.Before += "; systemctl is-active -q " + x[0] + " && echo " + v + "=1"
		r.Restore = v + "=; " + r.Restore + "\nif [ -n \"$" + v + "\" ]; then systemctl enable " + x[0] + "; systemctl reload " + x[0] + " || systemctl restart " + x[0] + "; else systemctl disable --now " + x[0] + "; fi"
	}
	r.Before += "; true"
	return r
}

func without(l, gone []string) []string {
	return slices.DeleteFunc(slices.Clone(l), func(s string) bool { return slices.Contains(gone, s) })
}

// balance writes what next needs to every server where that is something else than now, and keeps next.
func (m *Manager) balance(ctx context.Context, w io.Writer, what string, next []Service, floats []Float) error {
	st := m.State()
	floats = slices.DeleteFunc(slices.Clone(floats), func(f Float) bool {
		return !slices.ContainsFunc(next, func(s Service) bool { return s.Address == f.Address.String() })
	})
	cs, seen := []change{}, map[string]bool{}
	for _, s := range slices.Concat(st.Services, next) {
		for _, id := range []string{s.Server, s.Partner} {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			was, now := servesOn(id, st.Services, st.Floats), servesOn(id, next, floats)
			if was.in == now.in {
				continue
			}
			cs = append(cs, change{server: id, risky: balanceTrial(what), in: []byte(now.in), apply: balanceScript, args: []string{
				strings.Join(now.ports, " "), strings.Join(without(was.ports, now.ports), " "), strings.Join(now.units, " "), strings.Join(now.peers, " "), strings.Join(without(was.peers, now.peers), " ")}})
		}
	}
	if len(cs) > 0 {
		if _, err := m.safely(ctx, w, cs); err != nil {
			return err
		}
	}
	return m.keepServices(next, floats)
}

func (m *Manager) keepServices(l []Service, floats []Float) error {
	return m.update(func(st *State) { st.Services, st.Floats = l, floats })
}

// float finds the shared address of a service, or makes it from what the two servers say.
func (m *Manager) float(ctx context.Context, s Service, facts map[string]Facts) ([]Float, error) {
	floats := m.State().Floats
	ip, _ := netip.ParseAddr(s.Address)
	for _, f := range floats {
		if f.Address != ip {
			continue
		}
		if (f.Ends[0].Server == s.Server && f.Ends[1].Server == s.Partner) || (f.Ends[1].Server == s.Server && f.Ends[0].Server == s.Partner) {
			return floats, nil
		}
		return nil, admin.Refusedf("%s is shared by two other servers already", s.Address)
	}
	f := Float{Address: ip, Router: 86}
	for slices.ContainsFunc(floats, func(o Float) bool { return o.Router == f.Router }) {
		f.Router++
	}
	if f.Router > 255 {
		return nil, admin.Refusedf("there are too many shared addresses")
	}
	for i, id := range []string{s.Server, s.Partner} {
		e := FloatEnd{Server: id}
		for _, r := range facts[id].Routes {
			if !r.Direct || !r.Network.Contains(ip) || r.Network.IsSingleIP() || !deviceRE.MatchString(r.Device) {
				continue
			}
			for _, a := range facts[id].Addresses {
				if own, err := netip.ParseAddr(a); err == nil && r.Network.Contains(own) && own != ip {
					e.Own, e.Bits, e.Device = own, r.Network.Bits(), r.Device
				}
			}
		}
		if !e.Own.IsValid() {
			return nil, admin.Refusedf("%s has no card in the network of %s: the shared address is a free one of a network that both servers are in", m.o.Servers.Name(id), ip)
		}
		if slices.Contains(facts[id].Addresses, s.Address) {
			return nil, admin.Refusedf("%s is an address of %s itself: take a free one", ip, m.o.Servers.Name(id))
		}
		f.Ends[i] = e
	}
	h, err := m.host(s.Server)
	if err != nil {
		return nil, err
	}
	// Also one that does not answer a ping is found in the table of neighbours, once an entry of
	// somebody who has left is out of it.
	out, err := admin.Script(ctx, h, nil, `ip neigh flush to "$1" >/dev/null 2>&1; ping -c 2 -W 1 "$1" >/dev/null 2>&1; ip neigh show "$1" 2>/dev/null | grep -i lladdr >/dev/null && echo taken; true`, s.Address)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(out)) == "taken" {
		return nil, admin.Refusedf("something in the network has the address %s already: take a free one", ip)
	}
	return append(floats, f), nil
}

var deviceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)

// needBalancer installs what a service needs. What comes with a service of its own that would start at once is held back: a port could be taken, or an example be served.
func (m *Manager) needBalancer(ctx context.Context, w io.Writer, s Service) error {
	type need struct{ program, unit, name string }
	l := []need{{"haproxy", "haproxy", "HAProxy"}}
	if s.udp() {
		l = []need{{"nginx", "nginx", "Nginx"}}
	}
	if s.Partner != "" {
		l = append(l, need{"keepalived", "keepalived", "keepalived"})
	}
	for _, id := range []string{s.Server, s.Partner} {
		if id == "" {
			continue
		}
		h, err := m.host(id)
		if err != nil {
			return err
		}
		for _, n := range l {
			if err := ensure(ctx, h, n.program, func() error {
				say(w, "Installing %s on %s…", n.name, m.o.Servers.Name(id))
				if _, err := admin.Script(ctx, h, nil, `systemctl mask "$1" >/dev/null 2>&1; true`, n.unit); err != nil {
					return err
				}
				err := admin.Install(ctx, h, n.program, w)
				_, _ = admin.Script(context.WithoutCancel(ctx), h, nil, `systemctl unmask "$1" >/dev/null 2>&1; systemctl disable --now "$1" >/dev/null 2>&1; true`, n.unit)
				return err
			}); err != nil {
				return fmt.Errorf("%s: %w", m.o.Servers.Name(id), err)
			}
		}
		if !s.udp() {
			// HAProxy says how it does through its socket, which curl reads.
			if err := ensure(ctx, h, "curl", func() error { return admin.PackageJob(ctx, h, "install", []string{"curl"}, w) }); err != nil {
				return fmt.Errorf("%s: %w", m.o.Servers.Name(id), err)
			}
			continue
		}
		out, err := admin.Script(ctx, h, nil, `for x in /usr/lib/nginx/modules /usr/lib64/nginx/modules; do [ ! -e $x/ngx_stream_module.so ] || exit 0; done
nginx -V 2>&1 | grep -q -- '--with-stream\( \|$\)' && exit 0
if command -v apt-get >/dev/null; then echo libnginx-mod-stream; elif command -v dnf >/dev/null; then echo nginx-mod-stream; elif command -v pacman >/dev/null; then echo nginx-mod-stream; else echo none; fi`)
		if err != nil {
			return err
		}
		switch p := strings.TrimSpace(string(out)); p {
		case "":
		case "none":
			return admin.Refusedf("%s: this distribution's Nginx does not pass on UDP", m.o.Servers.Name(id))
		default:
			if err := admin.PackageJob(ctx, h, "install", []string{p}, w); err != nil {
				return fmt.Errorf("%s: %w", m.o.Servers.Name(id), err)
			}
		}
	}
	return nil
}

func (m *Manager) service(id string) (Service, error) {
	st := m.State()
	i := slices.IndexFunc(st.Services, func(s Service) bool { return s.ID == id })
	if i < 0 {
		return Service{}, admin.NotFoundf("there is no such service")
	}
	return st.Services[i], nil
}

// SaveService makes a service, or changes one.
func (m *Manager) SaveService(ctx context.Context, s Service, w io.Writer) error {
	if err := s.Check(); err != nil {
		return err
	}
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	if s.ID == "" {
		s.ID = newID()
	} else if old, err := m.service(s.ID); err != nil {
		return err
	} else if old.Server != s.Server {
		return admin.Refusedf("a service stays on its server: make a new one on the other")
	}
	if err := m.resolve(s.Backends); err != nil {
		return err
	}
	ids := slices.DeleteFunc([]string{s.Server, s.Partner}, func(id string) bool { return id == "" })
	facts, err := m.looks(ctx, ids)
	if err != nil {
		return err
	}
	all := m.State().Services
	for _, id := range ids {
		mine := slices.IndexFunc(all, func(o Service) bool { return o.on(id) && o.Port == s.Port && o.udp() == s.udp() })
		if mine >= 0 && all[mine].ID != s.ID {
			return admin.Refusedf("port %d of %s is the one of %q already", s.Port, m.o.Servers.Name(id), all[mine].Name)
		}
		used := facts[id].TCPPorts
		if s.udp() {
			used = facts[id].UDPPorts
		}
		if mine < 0 && slices.Contains(used, s.Port) {
			return admin.Refusedf("something else on %s listens on port %d already", m.o.Servers.Name(id), s.Port)
		}
		for _, b := range s.Backends {
			if b.Port == s.Port && slices.Contains(append(facts[id].Addresses, "127.0.0.1", "localhost", s.Address), b.Address) {
				return admin.Refusedf("%s is this very port: it would call itself", hostPort(b.Address, b.Port))
			}
		}
	}
	floats := m.State().Floats
	if s.Partner != "" {
		if floats, err = m.float(ctx, s, facts); err != nil {
			return err
		}
	}
	if err := m.needBalancer(ctx, w, s); err != nil {
		return err
	}
	s.Changed = m.now().UTC()
	next := append(slices.DeleteFunc(slices.Clone(all), func(o Service) bool { return o.ID == s.ID }), s)
	say(w, "Setting up port %d on %s…", s.Port, m.o.Servers.Name(s.Server))
	if err := m.balance(ctx, w, "Service "+label(s.Name), next, floats); err != nil {
		return err
	}
	if s.Address != "" {
		say(w, "%s is served at %s, port %d.", s.Name, s.Address, s.Port)
	} else {
		say(w, "%s is served on port %d.", s.Name, s.Port)
	}
	return nil
}

// DeleteService takes one away; force forgets it also where a server cannot be asked.
func (m *Manager) DeleteService(ctx context.Context, id string, force bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	s, err := m.service(id)
	if err != nil {
		return err
	}
	st := m.State()
	next := slices.DeleteFunc(st.Services, func(o Service) bool { return o.ID == id })
	err = m.balance(ctx, w, "Delete the service "+label(s.Name), next, st.Floats)
	if err == nil || !force {
		return err
	}
	say(w, "What could not be reached keeps its side: %v", err)
	return m.keepServices(next, slices.DeleteFunc(st.Floats, func(f Float) bool {
		return !slices.ContainsFunc(next, func(o Service) bool { return o.Address == f.Address.String() })
	}))
}

// followServices gives the services the addresses that their machines have now.
func (m *Manager) followServices(ctx context.Context) {
	st := m.State()
	next, moved := clone(st.Services), false
	for i := range next {
		moved = m.resolve(next[i].Backends) == nil && !slices.Equal(next[i].Backends, st.Services[i].Backends) || moved
	}
	if moved {
		m.warn("services follow their machines", m.balance(ctx, io.Discard, "Services follow their machines", next, st.Floats))
	}
}

// ---- How they do -----------------------------------------------------------------------------

// ServiceState is what HAProxy says of a service.
type ServiceState struct {
	// Connections now, and since HAProxy last started; Refused were not from an allowed network.
	Connections   int            `json:"connections"`
	Total         int64          `json:"total"`
	Refused       int64          `json:"refused"`
	ReceivedBytes int64          `json:"receivedBytes"`
	SentBytes     int64          `json:"sentBytes"`
	Backends      []BackendState `json:"backends"`
}

// BackendState is one server behind it, in the order of the service.
type BackendState struct {
	Up bool `json:"up"`
	// Seconds it has been so.
	Seconds     int64 `json:"seconds"`
	Connections int   `json:"connections"`
	Total       int64 `json:"total"`
	// Why it is down, in HAProxy's words.
	Why string `json:"why,omitempty"`
}

// ServerServices is how the services of one server do.
type ServerServices struct {
	// Services by their id. Nobody asks what is behind a UDP service: it has only itself.
	Services map[string]ServiceState `json:"services"`
	// Has are the shared addresses that this server has now.
	Has []string `json:"has"`
}

// ServicesUp asks a server how all of its services do.
func (m *Manager) ServicesUp(ctx context.Context, server string) (ServerServices, error) {
	r, st := ServerServices{Has: []string{}}, m.State()
	if !slices.ContainsFunc(st.Services, func(s Service) bool { return s.on(server) }) {
		return r, admin.NotFoundf("this server has no services of ours")
	}
	h, err := m.host(server)
	if err != nil {
		return r, err
	}
	out, err := admin.Script(ctx, h, nil, `for u in `+balanceUnit+` `+udpUnit+`; do [ ! -e "/etc/systemd/system/$u" ] || systemctl is-active -q "$u" || { echo "${u%.service} does not run on this server." >&2; exit 1; }; done
echo @@addresses; ip -4 -o addr show 2>/dev/null
echo @@stats; [ -S `+balanceSock+` ] || exit 0; command -v curl >/dev/null 2>&1 || { echo "curl is not installed on this server." >&2; exit 1; }
curl -sf -m 10 --unix-socket `+balanceSock+` 'http://localhost/;csv'`)
	if err != nil {
		return r, err
	}
	s := admin.Sections(out)
	r.Services = readServices(s["stats"])
	for _, x := range st.Services {
		if x.on(server) && x.udp() {
			r.Services[x.ID] = ServiceState{Backends: []BackendState{}}
		}
	}
	for _, f := range st.Floats {
		if strings.Contains(s["addresses"], " "+f.Address.String()+"/") {
			r.Has = append(r.Has, f.Address.String())
		}
	}
	return r, nil
}

func readServices(text string) map[string]ServiceState {
	out := map[string]ServiceState{}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "# ")))
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		return out
	}
	col := map[string]int{}
	for i, n := range rows[0] {
		col[n] = i
	}
	for _, row := range rows[1:] {
		get := func(n string) string {
			if i, ok := col[n]; ok && i < len(row) {
				return row[i]
			}
			return ""
		}
		num := func(n string) int64 { v, _ := strconv.ParseInt(get(n), 10, 64); return v }
		id, ours := strings.CutPrefix(get("pxname"), "vm")
		if !ours || !idRE.MatchString(id) {
			continue
		}
		s := out[id]
		switch get("svname") {
		case "FRONTEND":
			s.Connections, s.Total, s.Refused, s.ReceivedBytes, s.SentBytes = int(num("scur")), num("stot"), num("dcon"), num("bin"), num("bout")
		case "BACKEND":
		default:
			b := BackendState{Up: strings.HasPrefix(get("status"), "UP"), Seconds: num("lastchg"), Connections: int(num("scur")), Total: num("stot")}
			if !b.Up {
				b.Why = strings.TrimSpace(get("check_status") + " " + get("last_chk"))
			}
			s.Backends = append(s.Backends, b)
		}
		out[id] = s
	}
	return out
}
