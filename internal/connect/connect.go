// Package connect joins servers and publishes what runs on them: private networks (WireGuard),
// devices let into them, tunnels to firewalls of others (IPsec), reverse proxies and tunnels from
// servers behind NAT. The servers are those of internal/admin. What is
// written on them is made by pure functions from the state kept here; nothing secret but
// hashes of passwords is in it, and private keys of servers never leave them.
//
// A change that could cut a server off is on trial there (admin.Try): it is kept only when
// VirtoMir can still sign in with a new connection, and else undone by the server itself.
package connect

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/sealed"
)

// Servers finds the servers of internal/admin.
type Servers interface {
	Host(id string) (admin.Host, error)
	Name(id string) string
}

// Options are what a Manager works with.
type Options struct {
	Servers Servers
	// Hash makes the $6$ hash of a password that nginx checks.
	Hash func(password string) (string, error)
	// MachineAddress is where a machine is now; proxies follow it.
	MachineAddress func(uuid string) (string, error)
	Log            *slog.Logger
}

// Manager keeps the connections. One change runs at a time.
type Manager struct {
	o    Options
	file *sealed.File
	now  func() time.Time
	// settle is how long handshakes get before a new network is judged.
	settle time.Duration

	op sync.Mutex // held during a change
	mu sync.Mutex // guards st
	st State
}

// State is everything that was set up.
type State struct {
	Networks []Network `json:"networks"`
	Proxies  []Proxy   `json:"proxies"`
	Tunnels  []Tunnel  `json:"tunnels"`
	Gateways []Gateway `json:"gateways"`
	Tailnets []Tailnet `json:"tailnets"`
	Services []Service `json:"services"`
	Floats   []Float   `json:"floats"`
	Exits    []Exit    `json:"exits"`
}

// Open reads the state of path; empty: it lives in memory. The Manager works also with an error.
func Open(path string, o Options) (*Manager, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	m := &Manager{o: o, now: time.Now, settle: 12 * time.Second}
	if path == "" {
		return m, nil
	}
	var err error
	m.file, err = sealed.Open(path, &m.st)
	return m, err
}

// State returns a copy.
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clone(m.st)
}

func clone[T any](v T) (out T) {
	b, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		panic(err) // plain data
	}
	return out
}

// update changes the state and saves it.
func (m *Manager) update(f func(*State)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := clone(m.st)
	f(&next)
	if m.file != nil {
		if err := m.file.Save(next); err != nil {
			return fmt.Errorf("save the connections: %w", err)
		}
	}
	m.st = clone(next) // the caller's lists stay the caller's
	return nil
}

// begin lets one change run at a time: two could choose the same address or port.
func (m *Manager) begin() (end func(), err error) {
	if !m.op.TryLock() {
		return nil, admin.Refusedf("another change of the connections is running; try again when it is done")
	}
	return m.op.Unlock, nil
}

func (m *Manager) host(id string) (admin.Host, error) {
	h, err := m.o.Servers.Host(id)
	if err != nil {
		return nil, err
	}
	if admin.IsWindows(h) {
		return nil, admin.Refusedf("%s runs Windows; this works on servers with Linux", m.o.Servers.Name(id))
	}
	return h, nil
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var idRE = regexp.MustCompile(`^[0-9a-f]{8}$`)

func say(w io.Writer, f string, a ...any) { fmt.Fprintf(w, f+"\n", a...) }

// ---- What may stand in a script or a configuration ------------------------------------------

var (
	nameRE   = regexp.MustCompile(`^[\pL\pN][\pL\pN ._-]{0,59}$`)
	hostRE   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
	domainRE = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	fileRE   = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]+$`)
	keyRE    = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)
	userRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)
	emailRE  = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}@([a-z0-9-]+\.)+[a-z0-9-]+$`)
	serverRE = regexp.MustCompile(`^(host|(vm|ssh)-[0-9a-f-]{8,36})$`)
)

// checkHost takes a name or an address, without a port.
func checkHost(s string) error {
	if _, err := netip.ParseAddr(s); err == nil && !strings.Contains(s, "%") {
		return nil
	}
	// Digits and dots alone are an address with a mistake, not a name.
	if len(s) > 253 || !hostRE.MatchString(s) || strings.Trim(s, "0123456789.") == "" {
		return admin.Invalidf("%q is not an address or a name", s)
	}
	return nil
}

func checkPort(p int) error {
	if p < 1 || p > 65535 {
		return admin.Invalidf("a port is between 1 and 65535")
	}
	return nil
}

func checkName(s string) error {
	if !nameRE.MatchString(s) {
		return admin.Invalidf("give it a name of letters, digits, spaces, dots and dashes")
	}
	return nil
}

func checkServer(s string) error {
	if !serverRE.MatchString(s) {
		return admin.Invalidf("choose a server")
	}
	return nil
}

// networks reads a list of networks or addresses and writes each the usual way.
func networks(l []string) ([]netip.Prefix, error) {
	out := []netip.Prefix{}
	for _, s := range l {
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil {
			a, aerr := netip.ParseAddr(strings.TrimSpace(s))
			if aerr != nil || a.Zone() != "" {
				return nil, admin.Invalidf("%q is not a network like 192.168.1.0/24", s)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p = p.Masked(); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func texts[T fmt.Stringer](l []T) []string {
	out := make([]string, len(l))
	for i, x := range l {
		out[i] = x.String()
	}
	return out
}

// label makes a comment of a name: one line, and nothing in it that reads like a setting.
func label(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-:@", r) {
			return r
		}
		return ' '
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func sum(text string) string { h := sha256.Sum256([]byte(text)); return hex.EncodeToString(h[:]) }

// ---- Changes on several servers at once ------------------------------------------------------

type change struct {
	server string
	risky  admin.Risky
	in     []byte
	apply  string
	args   []string
}

// each runs f for every server, a few at a time, and returns the errors by server.
func each(ids []string, f func(id string) error) map[string]error {
	errs := map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, id := range ids {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := f(id); err != nil {
				mu.Lock()
				errs[id] = err
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errs
}

func (m *Manager) firstOf(errs map[string]error) error {
	ids := make([]string, 0, len(errs))
	for id := range errs {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	return fmt.Errorf("%s: %w", m.o.Servers.Name(ids[0]), errs[ids[0]])
}

// safely makes changes on trial, one per server: all of them are kept when every server still
// lets VirtoMir sign in, or none. unsure are servers that may have kept theirs all the same.
func (m *Manager) safely(ctx context.Context, w io.Writer, cs []change) (unsure []string, err error) {
	by, ids := map[string]change{}, []string{}
	for _, c := range cs {
		by[c.server] = c
		ids = append(ids, c.server)
	}
	hosts := map[string]admin.Host{}
	for _, id := range ids {
		if hosts[id], err = m.host(id); err != nil {
			return nil, fmt.Errorf("%s: %w", m.o.Servers.Name(id), err)
		}
	}
	errs := each(ids, func(id string) error {
		c := by[id]
		return admin.Try(ctx, hosts[id], c.risky, c.in, c.apply, c.args...)
	})
	tried := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return errs[id] != nil })
	if len(errs) == 0 {
		say(w, "Checking that every server can still be reached…")
		errs = each(ids, func(id string) error {
			admin.Reconnect(hosts[id])
			if _, err := admin.Script(ctx, hosts[id], nil, "true"); err != nil {
				return admin.Refusedf("it could not be reached after the change, so it puts the old state back by itself: %v", err)
			}
			return nil
		})
	}
	if len(errs) > 0 {
		// Those that cannot be reached undo it when their time is up.
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
		defer cancel()
		_ = each(tried, func(id string) error { return admin.EndTrial(undo, hosts[id], false) })
		return nil, m.firstOf(errs)
	}
	errs = each(ids, func(id string) error { return admin.EndTrial(ctx, hosts[id], true) })
	if len(errs) > 0 {
		return ids, m.firstOf(errs)
	}
	return nil, nil
}

// quietInstall installs what comes with a service that would start at once, without letting it:
// a port could be taken, or an example be served.
func quietInstall(ctx context.Context, h admin.Host, units []string, install func() error) error {
	if _, err := admin.Script(ctx, h, nil, `systemctl mask "$@" >/dev/null 2>&1; true`, units...); err != nil {
		return err
	}
	err := install()
	_, _ = admin.Script(context.WithoutCancel(ctx), h, nil, `systemctl unmask "$@" >/dev/null 2>&1; for u; do systemctl disable --now "$u" >/dev/null 2>&1; done; true`, units...)
	return err
}

// ensure installs a program where it is missing.
func ensure(ctx context.Context, h admin.Host, program string, install func() error) error {
	out, err := admin.Script(ctx, h, nil, `command -v "$1" >/dev/null 2>&1 && echo yes; true`, program)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) == "yes" {
		return nil
	}
	return install()
}

// ---- What a server is like -------------------------------------------------------------------

// Route is a network a server reaches, and by which card.
type Route struct {
	Network netip.Prefix `json:"network"`
	Device  string       `json:"device"`
	// Direct: the server has an address in it.
	Direct bool `json:"direct"`
}

// Facts are what the forms need to know of a server.
type Facts struct {
	Addresses []string `json:"addresses"`
	// Suggested is the address the others most likely reach it by.
	Suggested string `json:"suggested"`
	// Private: none of its addresses is one of the Internet's.
	Private  bool     `json:"private"`
	Routes   []Route  `json:"routes"`
	Tools    []string `json:"tools"`
	UDPPorts []int    `json:"udpPorts"`
	TCPPorts []int    `json:"tcpPorts"`
}

const factsScript = `echo @@addresses; ip -4 -o addr show scope global 2>/dev/null || ip -4 addr show
echo @@routes; ip -4 route show table all 2>/dev/null || ip -4 route
echo @@tools; for p in wg-quick nginx caddy certbot curl ssh; do command -v "$p" >/dev/null 2>&1 && echo "$p"; done
echo @@udp; ss -Huln 2>/dev/null | awk '{print $4}'; echo @@tcp; ss -Htln 2>/dev/null | awk '{print $4}'; true`

// Look asks a server.
func (m *Manager) Look(ctx context.Context, id string) (Facts, error) {
	h, err := m.host(id)
	if err != nil {
		return Facts{}, err
	}
	out, err := admin.Script(ctx, h, nil, factsScript)
	if err != nil {
		return Facts{}, err
	}
	f := parseFacts(out)
	if a := admin.Reached(h); a != "" {
		f.Suggested = a
	}
	return f, nil
}

func parseFacts(out []byte) Facts {
	s := admin.Sections(out)
	f := Facts{Addresses: []string{}, Private: true, Routes: []Route{}, Tools: strings.Fields(s["tools"]), UDPPorts: portsOf(s["udp"]), TCPPorts: portsOf(s["tcp"])}
	direct := []netip.Prefix{}
	for l := range strings.Lines(s["addresses"]) {
		w := strings.Fields(l)
		if i := slices.Index(w, "inet"); i >= 0 && i+1 < len(w) {
			p, err := netip.ParsePrefix(w[i+1])
			if err != nil || p.Addr().IsLoopback() || p.Addr().IsLinkLocalUnicast() {
				continue
			}
			f.Addresses = append(f.Addresses, p.Addr().String())
			direct = append(direct, p.Masked())
			if !p.Addr().IsPrivate() && !shared.Contains(p.Addr()) {
				f.Private = false
				f.Suggested = p.Addr().String()
			}
		}
	}
	if f.Suggested == "" && len(f.Addresses) > 0 {
		f.Suggested = f.Addresses[0]
	}
	for l := range strings.Lines(s["routes"]) {
		w := strings.Fields(l)
		if len(w) == 0 {
			continue
		}
		if slices.Contains([]string{"broadcast", "local", "multicast", "anycast"}, w[0]) {
			continue
		}
		if slices.Contains([]string{"unicast", "blackhole", "unreachable", "prohibit"}, w[0]) {
			w = w[1:]
		}
		ps, err := networks(w[:min(1, len(w))])
		if err != nil || len(ps) == 0 || ps[0].Bits() < 4 || ps[0].Addr().IsLinkLocalUnicast() || ps[0].Addr().IsLoopback() {
			continue // the way to everywhere else
		}
		r := Route{Network: ps[0], Direct: slices.Contains(direct, ps[0])}
		if i := slices.Index(w, "dev"); i >= 0 && i+1 < len(w) {
			r.Device = w[i+1]
		}
		if !slices.Contains(f.Routes, r) {
			f.Routes = append(f.Routes, r)
		}
	}
	return f
}

// shared is the range of carriers' NAT, which Tailscale uses too.
var shared = netip.MustParsePrefix("100.64.0.0/10")

func portsOf(s string) []int {
	out := []int{}
	for _, a := range strings.Fields(s) {
		n := 0
		if _, err := fmt.Sscanf(a[strings.LastIndex(a, ":")+1:], "%d", &n); err == nil && n > 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// freePort is the first from first on that nobody uses.
func freePort(first int, used ...[]int) int {
	for p := first; p < 65536; p++ {
		if !slices.ContainsFunc(used, func(l []int) bool { return slices.Contains(l, p) }) {
			return p
		}
	}
	return 0
}

// FreeNetwork is a private /24 that overlaps nothing of used.
func FreeNetwork(used []netip.Prefix) (netip.Prefix, bool) {
	try := func(a, b byte) (netip.Prefix, bool) {
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{a, b, 0, 0}), 24)
		for c := range 256 {
			p = netip.PrefixFrom(netip.AddrFrom4([4]byte{a, b, byte(c), 0}), 24)
			if !slices.ContainsFunc(used, p.Overlaps) {
				return p, true
			}
		}
		return p, false
	}
	for b := 86; b < 256; b++ { // low ones are what others choose
		if p, ok := try(10, byte(b)); ok {
			return p, true
		}
	}
	for b := 31; b >= 16; b-- {
		if p, ok := try(172, byte(b)); ok {
			return p, true
		}
	}
	return try(192, 168)
}

// ---- What goes on by itself ------------------------------------------------------------------

// Run shuts expired devices out, gives servers that could not be reached what they missed, and
// lets proxies follow their machines, until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		m.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) tick(ctx context.Context) {
	end, err := m.begin()
	if err != nil {
		return
	}
	defer end()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	m.expire(ctx)
	m.catchUp(ctx)
	m.follow(ctx)
	m.followServices(ctx)
}

func (m *Manager) warn(what string, err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		m.o.Log.Warn(what, "err", err)
	}
}
