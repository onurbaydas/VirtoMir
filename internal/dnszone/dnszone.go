// Package dnszone is a small authoritative DNS server for the machines' names (#62): an
// existing DNS delegates vms.example.com to it, or copies the zone from it (AXFR). It answers
// only for its own zone and the machines' reverse names, and never asks other servers.
package dnszone

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

// Config is this host's DNS server.
type Config struct {
	Enabled bool   `json:"enabled"`
	Zone    string `json:"zone"` // vms.example.com
	// Listen are the host's addresses it answers on, port 53.
	Listen []string `json:"listen"`
	// Transfer are the servers that may copy the whole zone (AXFR).
	Transfer []string `json:"transfer"`
	// Networks limits the names to machines on these networks (empty = all).
	Networks []string `json:"networks"`
	TTL      uint32   `json:"ttl"` // seconds
}

var zoneRE = regexp.MustCompile(`^([a-z0-9_]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Validate checks the settings and brings them into their usual form.
func (c *Config) Validate() error {
	bad := sharedstore.Invalidf
	c.Zone = strings.ToLower(strings.Trim(strings.TrimSpace(c.Zone), "."))
	if c.TTL == 0 {
		c.TTL = 60
	}
	for _, l := range []*[]string{&c.Listen, &c.Transfer, &c.Networks} {
		if *l == nil {
			*l = []string{}
		}
	}
	if c.Zone != "" && (len(c.Zone) > 200 || !zoneRE.MatchString(c.Zone)) {
		return bad("%q is not a zone name such as vms.example.com", c.Zone)
	}
	if c.TTL > 86400 {
		return bad("names are kept for at most a day (86400 seconds)")
	}
	for i, a := range c.Listen {
		ip, err := netip.ParseAddr(a)
		if err != nil || ip.IsUnspecified() || ip.Zone() != "" {
			return bad("%q is not an address of this host", a)
		}
		c.Listen[i] = ip.String()
	}
	for i, n := range c.Transfer {
		p, err := prefix(n)
		if err != nil {
			return bad("%q is not an address or network", n)
		}
		c.Transfer[i] = p.String()
	}
	if c.Enabled && c.Zone == "" {
		return bad("name the zone, for example vms.example.com")
	}
	if c.Enabled && len(c.Listen) == 0 {
		return bad("choose at least one address to answer on")
	}
	return nil
}

func prefix(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// Name is a machine's label in the zone ("" when nothing usable is left).
func Name(machine string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(machine) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	return s
}

// Host is a machine's name and addresses.
type Host struct {
	Name      string       `json:"name"`
	Addresses []netip.Addr `json:"addresses"`
}

// zone is everything the server knows, by lower-case full name with the final dot.
type zone struct {
	origin string // vms.example.com.
	ns     string
	serial uint32
	ttl    uint32
	addrs  map[string][]netip.Addr
	ptrs   map[string]string
}

// ReverseName is the PTR name of an address.
func ReverseName(ip netip.Addr) string {
	if ip.Is4() {
		b := ip.As4()
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa.", b[3], b[2], b[1], b[0])
	}
	b := ip.As16()
	var s strings.Builder
	for i := len(b) - 1; i >= 0; i-- {
		fmt.Fprintf(&s, "%x.%x.", b[i]&15, b[i]>>4)
	}
	return s.String() + "ip6.arpa."
}

func build(c Config, hosts []Host, serial uint32) *zone {
	z := &zone{origin: c.Zone + ".", serial: serial, ttl: c.TTL, addrs: map[string][]netip.Addr{}, ptrs: map[string]string{}}
	z.ns = "ns." + z.origin
	for _, a := range c.Listen {
		if ip, err := netip.ParseAddr(a); err == nil {
			z.addrs[z.ns] = append(z.addrs[z.ns], ip)
		}
	}
	for _, h := range hosts {
		n := Name(h.Name)
		if n == "" || n == "ns" {
			continue
		}
		full := n + "." + z.origin
		for _, a := range h.Addresses {
			a = a.Unmap()
			if !slices.Contains(z.addrs[full], a) {
				z.addrs[full] = append(z.addrs[full], a)
			}
			if _, ok := z.ptrs[ReverseName(a)]; !ok {
				z.ptrs[ReverseName(a)] = full
			}
		}
	}
	for _, l := range z.addrs {
		slices.SortFunc(l, netip.Addr.Compare)
	}
	return z
}

func (z *zone) same(o *zone) bool {
	return o != nil && z.origin == o.origin && z.ttl == o.ttl && maps.Equal(z.ptrs, o.ptrs) &&
		maps.EqualFunc(z.addrs, o.addrs, func(a, b []netip.Addr) bool { return slices.Equal(a, b) })
}

// ---- Answers ------------------------------------------------------------------------------

type rrs struct {
	name string
	body dnsmessage.ResourceBody
}

func (z *zone) soa() rrs {
	return rrs{z.origin, &dnsmessage.SOAResource{NS: dnsmessage.MustNewName(z.ns), MBox: dnsmessage.MustNewName("hostmaster." + z.origin),
		Serial: z.serial, Refresh: 300, Retry: 60, Expire: 604800, MinTTL: 30}}
}

func addressRR(name string, a netip.Addr) rrs {
	if a.Is4() {
		return rrs{name, &dnsmessage.AResource{A: a.As4()}}
	}
	return rrs{name, &dnsmessage.AAAAResource{AAAA: a.As16()}}
}

// lookup answers one question: the records, whether the name exists, whether it is ours.
func (z *zone) lookup(name string, t dnsmessage.Type) (out []rrs, exists, ours bool) {
	name = strings.ToLower(name)
	if to, ok := z.ptrs[name]; ok {
		if t == dnsmessage.TypePTR || t == dnsmessage.TypeALL {
			out = append(out, rrs{name, &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(to)}})
		}
		return out, true, true
	}
	if name != z.origin && !strings.HasSuffix(name, "."+z.origin) {
		return nil, false, false
	}
	any := t == dnsmessage.TypeALL
	if name == z.origin {
		if any || t == dnsmessage.TypeSOA {
			out = append(out, z.soa())
		}
		if any || t == dnsmessage.TypeNS {
			out = append(out, rrs{name, &dnsmessage.NSResource{NS: dnsmessage.MustNewName(z.ns)}})
		}
		return out, true, true
	}
	l, ok := z.addrs[name]
	for _, a := range l {
		if any || a.Is4() && t == dnsmessage.TypeA || a.Is6() && t == dnsmessage.TypeAAAA {
			out = append(out, addressRR(name, a))
		}
	}
	return out, ok, true
}

func (z *zone) all() []rrs {
	out := []rrs{z.soa(), {z.origin, &dnsmessage.NSResource{NS: dnsmessage.MustNewName(z.ns)}}}
	for _, n := range slices.Sorted(maps.Keys(z.addrs)) {
		for _, a := range z.addrs[n] {
			out = append(out, addressRR(n, a))
		}
	}
	return append(out, z.soa())
}

const typeAXFR = dnsmessage.TypeAXFR

// respond writes the answer to a query; nil = say nothing. limit is the most bytes UDP may
// carry (0 = TCP).
func (z *zone) respond(query []byte, mayCopy bool, limit int) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil || h.Response {
		return nil
	}
	head := dnsmessage.Header{ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired}
	fail := func(code dnsmessage.RCode, q ...dnsmessage.Question) []byte {
		head.RCode = code
		out, _ := (&dnsmessage.Message{Header: head, Questions: q}).Pack()
		return out
	}
	if h.OpCode != 0 {
		return fail(dnsmessage.RCodeNotImplemented)
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) != 1 {
		return fail(dnsmessage.RCodeFormatError)
	}
	q := qs[0]
	if q.Class != dnsmessage.ClassINET && q.Class != dnsmessage.ClassANY {
		return fail(dnsmessage.RCodeRefused, q)
	}
	if limit > 0 {
		limit = min(limit, 512)
		if size := ednsSize(&p); size > limit {
			limit = min(size, 1232)
		}
	}
	var answers, authority []rrs
	if q.Type == typeAXFR {
		if limit > 0 || !mayCopy || !strings.EqualFold(q.Name.String(), z.origin) {
			return fail(dnsmessage.RCodeRefused, q)
		}
		answers = z.all()
	} else {
		var exists, ours bool
		answers, exists, ours = z.lookup(q.Name.String(), q.Type)
		if !ours {
			return fail(dnsmessage.RCodeRefused, q)
		}
		if !exists {
			head.RCode = dnsmessage.RCodeNameError
		}
		if len(answers) == 0 {
			authority = append(authority, z.soa())
		}
	}
	head.Authoritative = true
	m := dnsmessage.Message{Header: head, Questions: qs, Answers: z.resources(answers), Authorities: z.resources(authority)}
	out, err := m.Pack()
	if err != nil {
		return fail(dnsmessage.RCodeServerFailure, q)
	}
	if limit > 0 && len(out) > limit {
		m.Answers, m.Authorities, m.Truncated = nil, nil, true
		out, _ = m.Pack()
	}
	return out
}

func (z *zone) resources(l []rrs) []dnsmessage.Resource {
	out := make([]dnsmessage.Resource, 0, len(l))
	for _, r := range l {
		n, err := dnsmessage.NewName(r.name)
		if err != nil {
			continue
		}
		out = append(out, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET, TTL: z.ttl}, Body: r.body})
	}
	return out
}

func ednsSize(p *dnsmessage.Parser) int {
	if p.SkipAllAnswers() != nil || p.SkipAllAuthorities() != nil {
		return 0
	}
	for {
		h, err := p.AdditionalHeader()
		if err != nil {
			return 0
		}
		if h.Type == dnsmessage.TypeOPT {
			return int(h.Class)
		}
		if p.SkipAdditional() != nil {
			return 0
		}
	}
}

// ---- Server -------------------------------------------------------------------------------

// Status is what the server does now.
type Status struct {
	Running   []string `json:"running"` // the addresses that answer
	Errors    []string `json:"errors"`
	Names     int      `json:"names"`
	Serial    uint32   `json:"serial,omitempty"`
	Questions int64    `json:"questions"`
}

// Server is this host's DNS server.
type Server struct {
	Path string // its settings
	Log  *slog.Logger
	// Hosts returns every machine that gets a name.
	Hosts func(ctx context.Context, c Config) ([]Host, error)
	Port  int // 53; tests use another

	mu    sync.Mutex
	cfg   Config
	socks map[string]func()
	errs  map[string]string
	zone  atomic.Pointer[zone]
	asked atomic.Int64
}

// Load reads the settings.
func (s *Server) Load() error {

	s.socks, s.errs = map[string]func(){}, map[string]string{}
	if s.Port == 0 {
		s.Port = 53
	}
	s.cfg = Config{}
	_ = s.cfg.Validate()
	raw, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return atomicfile.Quarantine(s.Path, err)
	}
	if err := c.Validate(); err != nil {
		return err
	}
	s.cfg = c
	return nil
}

// Config returns the settings.
func (s *Server) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// SetConfig saves new settings and starts to use them.
func (s *Server) SetConfig(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	if err := atomicfile.Write(s.Path, raw, 0o600); err != nil {
		s.mu.Unlock()
		return err
	}
	s.cfg = c
	s.mu.Unlock()
	s.refresh(ctx)
	return nil
}

// Status returns what the server does now.
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Running: slices.Sorted(maps.Keys(s.socks)), Errors: []string{}, Questions: s.asked.Load()}
	if st.Running == nil {
		st.Running = []string{}
	}
	for _, a := range slices.Sorted(maps.Keys(s.errs)) {
		st.Errors = append(st.Errors, s.errs[a])
	}
	if z := s.zone.Load(); z != nil && len(s.socks) > 0 {
		st.Names, st.Serial = len(z.addrs)-1, z.serial
	}
	return st
}

// Run answers until ctx ends and reads the machines' addresses anew every 15 s.
func (s *Server) Run(ctx context.Context) {
	for {
		s.refresh(ctx)
		select {
		case <-ctx.Done():
			s.listen(Config{})
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (s *Server) refresh(ctx context.Context) {
	c := s.Config()
	if !c.Enabled {
		s.listen(Config{})
		return
	}
	hosts, err := s.Hosts(ctx, c)
	if err != nil && s.zone.Load() == nil {
		hosts = nil // answer for the zone itself until libvirt is back
	} else if err != nil {
		s.listen(c)
		return
	}
	old := s.zone.Load()
	serial := uint32(time.Now().Unix())
	if old != nil && serial <= old.serial {
		serial = old.serial + 1
	}
	if z := build(c, hosts, serial); !z.same(old) {
		s.zone.Store(z)
	}
	s.listen(c)
}

// listen opens the sockets of c and closes the others.
func (s *Server) listen(c Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for a, stop := range s.socks {
		if !c.Enabled || !slices.Contains(c.Listen, a) {
			stop()
			delete(s.socks, a)
		}
	}
	clear(s.errs)
	if !c.Enabled {
		return
	}
	for _, a := range c.Listen {
		if s.socks[a] != nil {
			continue
		}
		at := net.JoinHostPort(a, fmt.Sprint(s.Port))
		udp, err := net.ListenPacket("udp", at)
		if err != nil {
			s.errs[a] = "cannot answer on " + a + ": " + plain(err)
			continue
		}
		tcp, err := net.Listen("tcp", at)
		if err != nil {
			udp.Close()
			s.errs[a] = "cannot answer on " + a + ": " + plain(err)
			continue
		}
		go s.serveUDP(udp)
		go s.serveTCP(tcp)
		s.socks[a] = func() { udp.Close(); tcp.Close() }
		s.Log.Info("DNS server", "address", at, "zone", c.Zone)
	}
}

func plain(err error) string {
	if strings.Contains(err.Error(), "address already in use") {
		return "another DNS server uses port 53 there"
	}
	if strings.Contains(err.Error(), "cannot assign") {
		return "this host does not have that address now"
	}
	return err.Error()
}

func (s *Server) mayCopy(a net.Addr) bool {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	return slices.ContainsFunc(s.Config().Transfer, func(n string) bool {
		p, err := netip.ParsePrefix(n)
		return err == nil && p.Contains(ip)
	})
}

func (s *Server) serveUDP(c net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.asked.Add(1)
		if out := s.zone.Load().respond(buf[:n], false, 512); out != nil {
			_, _ = c.WriteTo(out, from)
		}
	}
}

func (s *Server) serveTCP(l net.Listener) {
	slots := make(chan struct{}, 64)
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		select {
		case slots <- struct{}{}:
			go func() { defer func() { <-slots }(); s.conn(c) }()
		default:
			c.Close()
		}
	}
}

func (s *Server) conn(c net.Conn) {
	defer c.Close()
	for range 100 {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		var n uint16
		if binary.Read(c, binary.BigEndian, &n) != nil {
			return
		}
		q := make([]byte, n)
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		s.asked.Add(1)
		out := s.zone.Load().respond(q, s.mayCopy(c.RemoteAddr()), 0)
		if out == nil || len(out) > 65535 {
			return
		}
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(out))), out...)); err != nil {
			return
		}
	}
}
