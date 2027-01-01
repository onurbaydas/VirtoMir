package connect

// Services that are not websites (databases, mail, games, remote desktops) on one port of a
// server, shared by several machines behind it, or with spares that step in. HAProxy does the
// work as a service of its own, so one that the server has already stays as it is.

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/netip"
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
	Tell    bool      `json:"tell,omitempty"`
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

const (
	balanceFile = "/etc/virtomir-balance.cfg"
	balanceUnit = "virtomir-balance.service"
	balanceSock = "/run/virtomir-balance/stats.sock"
)

// balanceConfig is HAProxy's configuration for all services of a server.
func balanceConfig(l []Service) string {
	b := &strings.Builder{}
	b.WriteString("# Written by VirtoMir, which writes it again with every change.\nglobal\n  log /dev/log local0 notice\n  user haproxy\n  group haproxy\n\n" +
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

const balanceService = `[Unit]
Description=Services shared by several machines (VirtoMir)
After=network-online.target
Wants=network-online.target

[Service]
Type=notify
RuntimeDirectory=virtomir-balance
RuntimeDirectoryMode=0700
ExecStart=/usr/bin/env haproxy -Ws -f ` + balanceFile + `
ExecReload=/usr/bin/env haproxy -c -q -f ` + balanceFile + `
ExecReload=/bin/kill -USR2 $MAINPID
KillMode=mixed
Restart=always
RestartSec=2
SuccessExitStatus=143
LimitNOFILE=65536
ProtectHome=yes
ProtectSystem=full
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
`

// balanceScript puts the configuration in place: $1 the ports it has now, $2 those that were
// opened and are not needed any more; the input is the unit, @@, and the configuration. No ports: all of it goes.
const balanceScript = `f=` + balanceFile + `; u=` + balanceUnit + `; t=/etc/systemd/system/$u
for p in $2; do closeport "$p/tcp"; done
if [ -z "$1" ]; then systemctl disable --now "$u" >/dev/null 2>&1; rm -f "$f" "$t"; systemctl daemon-reload; exit 0; fi
[ -d /run/systemd/system ] || { echo "This needs a server with systemd." >&2; exit 1; }
umask 022; while IFS= read -r l && [ "$l" != @@ ]; do printf '%s\n' "$l"; done >"$t"; cat >"$f"
[ -e /proc/net/if_inet6 ] || sed -i 's/^  bind :::\([0-9]*\) v4v6$/  bind *:\1/' "$f"
o=$(haproxy -c -f "$f" 2>&1) || { printf '%s\n' "$o" >&2; exit 1; }
systemctl daemon-reload; systemctl enable "$u" >/dev/null 2>&1
if systemctl is-active -q "$u"; then systemctl reload "$u" || exit 1; else systemctl start "$u" || { journalctl -u "$u" -n 5 --no-pager -o cat; exit 1; }; fi
for p in $1; do
  i=0; until [ -n "$(ss -Htln "sport = :$p" 2>/dev/null)" ]; do i=$((i+1)); [ $i -lt 10 ] || { echo "HAProxy does not listen on port $p." >&2; exit 1; }; sleep 0.5; done
  openport "$p/tcp" || exit 1
done`

func balanceTrial(what string) admin.Risky {
	return admin.Risky{What: what, Firewall: true, Paths: []string{balanceFile, "/etc/systemd/system/" + balanceUnit},
		Before: `systemctl is-active -q ` + balanceUnit + ` && echo balance=1; true`,
		Restore: `balance=; . "$d/state"; systemctl daemon-reload
if [ -n "$balance" ]; then systemctl reload ` + balanceUnit + ` || systemctl restart ` + balanceUnit + `; else systemctl disable --now ` + balanceUnit + `; fi`}
}

func portList(l []Service) string {
	out := []string{}
	for _, s := range l {
		out = append(out, strconv.Itoa(s.Port))
	}
	return strings.Join(out, " ")
}

func servicesOf(l []Service, server string) []Service {
	return slices.DeleteFunc(slices.Clone(l), func(s Service) bool { return s.Server != server })
}

// balance writes what a server has to serve: next in place of was.
func (m *Manager) balance(ctx context.Context, w io.Writer, what, server string, was, next []Service) error {
	gone := slices.DeleteFunc(slices.Clone(was), func(s Service) bool {
		return slices.ContainsFunc(next, func(o Service) bool { return o.Port == s.Port })
	})
	_, err := m.safely(ctx, w, []change{{server: server, risky: balanceTrial(what), apply: balanceScript,
		in: []byte(balanceService + "@@\n" + balanceConfig(next)), args: []string{portList(next), portList(gone)}}})
	return err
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
	h, err := m.host(s.Server)
	if err != nil {
		return err
	}
	f, err := m.Look(ctx, s.Server)
	if err != nil {
		return err
	}
	was := servicesOf(m.State().Services, s.Server)
	mine := slices.IndexFunc(was, func(o Service) bool { return o.Port == s.Port })
	if mine >= 0 && was[mine].ID != s.ID {
		return admin.Refusedf("port %d is the one of %q already", s.Port, was[mine].Name)
	}
	if mine < 0 && slices.Contains(f.TCPPorts, s.Port) {
		return admin.Refusedf("something else on this server listens on port %d already", s.Port)
	}
	for _, b := range s.Backends {
		if b.Port == s.Port && slices.Contains(append(f.Addresses, "127.0.0.1", "localhost"), b.Address) {
			return admin.Refusedf("%s is this very port: it would call itself", hostPort(b.Address, b.Port))
		}
	}
	if err := ensure(ctx, h, "haproxy", func() error {
		say(w, "Installing HAProxy on %s…", m.o.Servers.Name(s.Server))
		if err := admin.Install(ctx, h, "haproxy", w); err != nil {
			return err
		}
		// The packaged service would serve an example, or nothing; ours is another one.
		_, err := admin.Script(ctx, h, nil, `systemctl disable --now haproxy >/dev/null 2>&1; true`)
		return err
	}); err != nil {
		return err
	}
	s.Changed = m.now().UTC()
	next := append(slices.DeleteFunc(slices.Clone(was), func(o Service) bool { return o.ID == s.ID }), s)
	say(w, "Setting up port %d on %s…", s.Port, m.o.Servers.Name(s.Server))
	if err := m.balance(ctx, w, "Service "+label(s.Name), s.Server, was, next); err != nil {
		return err
	}
	if err := m.putServices(s.Server, next); err != nil {
		return err
	}
	say(w, "%s is served on port %d.", s.Name, s.Port)
	return nil
}

func (m *Manager) putServices(server string, l []Service) error {
	return m.update(func(st *State) {
		st.Services = append(slices.DeleteFunc(st.Services, func(o Service) bool { return o.Server == server }), l...)
	})
}

// DeleteService takes one away; force forgets it also where the server cannot be asked.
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
	was := servicesOf(m.State().Services, s.Server)
	next := slices.DeleteFunc(slices.Clone(was), func(o Service) bool { return o.ID == id })
	if err := m.balance(ctx, w, "Delete the service "+label(s.Name), s.Server, was, next); err != nil {
		if !force {
			return err
		}
		say(w, "%s keeps its side: %v", m.o.Servers.Name(s.Server), err)
	}
	return m.putServices(s.Server, next)
}

// followServices gives the services the addresses that their machines have now.
func (m *Manager) followServices(ctx context.Context) {
	all := m.State().Services
	done := map[string]bool{}
	for _, s := range all {
		if done[s.Server] {
			continue
		}
		done[s.Server] = true
		was := servicesOf(all, s.Server)
		next, moved := clone(was), false
		for i := range next {
			moved = m.resolve(next[i].Backends) == nil && !slices.Equal(next[i].Backends, was[i].Backends) || moved
		}
		if !moved {
			continue
		}
		err := m.balance(ctx, io.Discard, "Services follow their machines", s.Server, was, next)
		if err == nil {
			err = m.putServices(s.Server, next)
		}
		m.warn("the services of "+m.o.Servers.Name(s.Server)+" follow their machines", err)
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

// ServicesUp asks a server how all of its services do, by their id.
func (m *Manager) ServicesUp(ctx context.Context, server string) (map[string]ServiceState, error) {
	if len(servicesOf(m.State().Services, server)) == 0 {
		return nil, admin.NotFoundf("this server has no services of ours")
	}
	h, err := m.host(server)
	if err != nil {
		return nil, err
	}
	out, err := admin.Script(ctx, h, nil, `systemctl is-active -q `+balanceUnit+` || { echo "HAProxy does not run on this server." >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "curl is not installed on this server." >&2; exit 1; }
curl -sf -m 10 --unix-socket `+balanceSock+` 'http://localhost/;csv'`)
	if err != nil {
		return nil, err
	}
	return readServices(string(out)), nil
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
