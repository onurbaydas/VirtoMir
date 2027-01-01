package connect

// A way out through a server: programs that know SOCKS5 or HTTP proxies (browsers, curl, git,
// package managers) send their connections through it. A small program of ours does the work,
// with the Python that every distribution has: none has the same proxy as the others, and ours
// needs no rights. Both protocols send a password in the clear, so there is none: only the
// networks that were named may use it, best those of a private network.

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
)

// Exit is a server that others send connections through.
type Exit struct {
	Server string `json:"server"`
	Port   int    `json:"port"`
	// Allow are the networks that may use it; there is no "all".
	Allow []netip.Prefix `json:"allow"`
	// Inside: it also leads into the private networks that the server reaches, not only the internet.
	Inside  bool      `json:"inside,omitempty"`
	Changed time.Time `json:"changed,omitzero"`
}

// NewExit is one to save.
type NewExit struct {
	Server string   `json:"server"`
	Port   int      `json:"port"`
	Allow  []string `json:"allow"`
	Inside bool     `json:"inside"`
}

// Check says what is wrong with it without asking a server.
func (x NewExit) Check() error { _, err := x.exit(); return err }

func (x NewExit) exit() (Exit, error) {
	e := Exit{Server: x.Server, Port: x.Port, Inside: x.Inside}
	if err := checkServer(e.Server); err != nil {
		return e, err
	}
	if err := checkPort(e.Port); err != nil {
		return e, err
	}
	var err error
	if e.Allow, err = networks(x.Allow); err != nil {
		return e, err
	}
	if len(e.Allow) == 0 {
		return e, admin.Invalidf("say which networks may use it")
	}
	for _, p := range e.Allow {
		if p.Bits() < 8 || p.Addr().IsMulticast() || p.Addr().IsUnspecified() {
			return e, admin.Invalidf("%s is too wide: a proxy that everybody can use is abused within hours", p)
		}
	}
	return e, nil
}

const (
	exitFile = "/etc/virtomir-socks.py"
	exitUnit = "virtomir-socks.service"
)

//go:embed socks.py
var exitProgram string

// script is the program with its settings.
func (e Exit) script() string {
	quoted := make([]string, len(e.Allow))
	for i, p := range e.Allow {
		quoted[i] = strconv.Quote(p.String())
	}
	return fmt.Sprintf("# Written by VirtoMir, which writes it again with every change.\nPORT = %d\nALLOW = [%s]\nINSIDE = %s\n\n", e.Port, strings.Join(quoted, ", "), map[bool]string{true: "True", false: "False"}[e.Inside]) + exitProgram
}

// The program takes its port and gives up root by itself: systemd's ways to do that (DynamicUser,
// User with restrictions) do not work in unprivileged containers.
const exitUnitText = `[Unit]
Description=A way out for others, SOCKS and HTTP (VirtoMir)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/bin/env python3 -I ` + exitFile + `
CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_SETUID CAP_SETGID
Restart=always
RestartSec=3
LimitNOFILE=65536
ProtectHome=yes
ProtectSystem=strict
PrivateTmp=yes
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
`

// exitScript puts it in place: $1 its port, $2 the one before; the input is the script, a line with @@ and the unit.
const exitScript = `[ -d /run/systemd/system ] || { echo "This needs a server with systemd." >&2; exit 1; }
umask 022; t=` + exitFile + `; : >"$t" || exit 1
while IFS= read -r l; do if [ "$l" = @@ ]; then t=/etc/systemd/system/` + exitUnit + `; : >"$t" || exit 1; else printf '%s\n' "$l" >>"$t"; fi; done
[ -z "$2" ] || [ "$2" = "$1" ] || closeport "$2/tcp"
openport "$1/tcp" || exit 1
systemctl daemon-reload; systemctl enable ` + exitUnit + ` >/dev/null 2>&1; systemctl restart ` + exitUnit + ` || exit 1
i=0; until [ -n "$(ss -Htln "sport = :$1" 2>/dev/null)" ] && systemctl is-active -q ` + exitUnit + `; do i=$((i+1)); [ $i -lt 20 ] || { journalctl -u ` + exitUnit + ` -n 5 --no-pager -o cat >&2; exit 1; }; sleep 0.5; done; true`

func exitTrial(what string) admin.Risky {
	return admin.Risky{What: what, Firewall: true, Paths: []string{exitFile, "/etc/systemd/system/" + exitUnit},
		Before: `systemctl is-active -q ` + exitUnit + ` && echo socks=1; true`,
		Restore: `socks=; . "$d/state"; systemctl daemon-reload
if [ -n "$socks" ]; then systemctl enable ` + exitUnit + `; systemctl restart ` + exitUnit + `; else systemctl disable --now ` + exitUnit + `; fi`}
}

func (m *Manager) exit(server string) (Exit, error) {
	st := m.State()
	i := slices.IndexFunc(st.Exits, func(e Exit) bool { return e.Server == server })
	if i < 0 {
		return Exit{}, admin.NotFoundf("this server is no way out")
	}
	return st.Exits[i], nil
}

// SaveExit makes a server a way out, or changes one.
func (m *Manager) SaveExit(ctx context.Context, x NewExit, w io.Writer) error {
	e, err := x.exit()
	if err != nil {
		return err
	}
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	h, err := m.host(e.Server)
	if err != nil {
		return err
	}
	f, err := m.Look(ctx, e.Server)
	if err != nil {
		return err
	}
	before := ""
	if old, err := m.exit(e.Server); err == nil {
		before = strconv.Itoa(old.Port)
	}
	if before != strconv.Itoa(e.Port) && slices.Contains(f.TCPPorts, e.Port) {
		return admin.Refusedf("something else on %s listens on port %d already", m.o.Servers.Name(e.Server), e.Port)
	}
	if err := ensure(ctx, h, "python3", func() error { return admin.PackageJob(ctx, h, "install", []string{"python3"}, w) }); err != nil {
		return err
	}
	say(w, "Setting up port %d on %s…", e.Port, m.o.Servers.Name(e.Server))
	if _, err := m.safely(ctx, w, []change{{server: e.Server, risky: exitTrial("A way out"), in: []byte(e.script() + "@@\n" + exitUnitText), apply: exitScript, args: []string{strconv.Itoa(e.Port), before}}}); err != nil {
		return err
	}
	e.Changed = m.now().UTC()
	return m.update(func(s *State) {
		s.Exits = append(slices.DeleteFunc(s.Exits, func(o Exit) bool { return o.Server == e.Server }), e)
	})
}

// DeleteExit ends it; force forgets it also where the server cannot be asked.
func (m *Manager) DeleteExit(ctx context.Context, server string, force bool, w io.Writer) error {
	end, err := m.begin()
	if err != nil {
		return err
	}
	defer end()
	e, err := m.exit(server)
	if err != nil {
		return err
	}
	_, err = m.safely(ctx, w, []change{{server: server, risky: exitTrial("No way out any more"), args: []string{strconv.Itoa(e.Port)},
		apply: `closeport "$1/tcp"; systemctl disable --now ` + exitUnit + ` >/dev/null 2>&1; rm -f ` + exitFile + ` /etc/systemd/system/` + exitUnit + `; systemctl daemon-reload`}})
	if err != nil {
		if !force {
			return err
		}
		say(w, "%s keeps its side: %v", m.o.Servers.Name(server), err)
	}
	return m.update(func(s *State) {
		s.Exits = slices.DeleteFunc(s.Exits, func(o Exit) bool { return o.Server == server })
	})
}

// ExitState is how a way out does.
type ExitState struct {
	Running bool `json:"running"`
	// Connections are those of clients now.
	Connections int `json:"connections"`
	// Addresses are the server's: where clients find it.
	Addresses []string `json:"addresses"`
	// Why it does not run, in its own words.
	Why string `json:"why,omitempty"`
}

// ExitUp asks a server how it does.
func (m *Manager) ExitUp(ctx context.Context, server string) (ExitState, error) {
	r := ExitState{Addresses: []string{}}
	e, err := m.exit(server)
	if err != nil {
		return r, err
	}
	h, err := m.host(server)
	if err != nil {
		return r, err
	}
	out, err := admin.Script(ctx, h, nil, `echo @@on; systemctl is-active `+exitUnit+`; echo @@n; ss -Htn state established "sport = :$1" 2>/dev/null | wc -l
echo @@addresses; ip -o addr show scope global 2>/dev/null | awk '{split($4,a,"/"); print a[1]}'
echo @@why; systemctl is-active -q `+exitUnit+` || journalctl -u `+exitUnit+` -n 20 --no-pager -o cat 2>/dev/null | grep -i 'error' | tail -1; true`, strconv.Itoa(e.Port))
	if err != nil {
		return r, err
	}
	s := admin.Sections(out)
	r.Running = strings.TrimSpace(s["on"]) == "active"
	r.Connections, _ = strconv.Atoi(strings.TrimSpace(s["n"]))
	r.Addresses, r.Why = append(r.Addresses, strings.Fields(s["addresses"])...), strings.TrimSpace(s["why"])
	return r, nil
}
