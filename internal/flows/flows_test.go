package flows

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/netacl"
	"github.com/onurbaydas/virtomir/internal/netfwd"
	"github.com/onurbaydas/virtomir/internal/sdn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

const proc = `ipv4     2 tcp      6 431999 ESTABLISHED src=192.168.122.10 dst=192.168.122.20 sport=40000 dport=5432 packets=10 bytes=1000 src=192.168.122.20 dst=192.168.122.10 sport=5432 dport=40000 packets=8 bytes=5000 [ASSURED] mark=0 zone=0 use=2
ipv4     2 tcp      6 100 SYN_SENT src=203.0.113.9 dst=198.51.100.1 sport=50000 dport=8080 [UNREPLIED] src=192.168.122.10 dst=203.0.113.9 sport=80 dport=50000 mark=0 use=1
ipv6     10 udp      17 20 src=fd00::10 dst=fd00::20 sport=5353 dport=53 src=fd00::20 dst=fd00::10 sport=53 dport=5353 mark=0 use=1
nonsense
ipv4     2 icmp     1 20 src=192.168.122.10 dst=192.168.122.20 type=8 code=0 id=7 src=192.168.122.20 dst=192.168.122.10 type=0 code=0 id=7 use=1
`

func TestParseProc(t *testing.T) {
	cs, err := ParseProc(strings.NewReader(proc))
	if err != nil || len(cs) != 4 {
		t.Fatalf("%d %v", len(cs), err)
	}
	if c := cs[0]; c.Bytes != 6000 || !c.Counted || !c.Answered || c.target().Port() != 5432 {
		t.Errorf("%+v", c)
	}
	if c := cs[1]; c.Answered || c.Counted || c.target().String() != "192.168.122.10:80" { // behind a port forward
		t.Errorf("%+v", c)
	}
	if cs[2].Protocol != "udp" || cs[3].Protocol != "icmp" || cs[3].target().Port() != 0 {
		t.Errorf("%+v %+v", cs[2], cs[3])
	}
	// Picked up from the answering side.
	c, _ := procLine("ipv4 2 tcp 6 10 ESTABLISHED src=10.0.0.2 dst=10.0.0.1 sport=5432 dport=41000 src=10.0.0.1 dst=10.0.0.2 sport=41000 dport=5432")
	if c.From.String() != "10.0.0.1:41000" || c.target().String() != "10.0.0.2:5432" {
		t.Errorf("%+v", c)
	}
}

func attr(kind uint16, v ...byte) []byte {
	b := make([]byte, 4, 4+len(v)+3)
	binary.NativeEndian.PutUint16(b, uint16(4+len(v)))
	binary.NativeEndian.PutUint16(b[2:], kind)
	b = append(b, v...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func message(kind uint16, body []byte) []byte {
	b := make([]byte, 16)
	binary.NativeEndian.PutUint32(b, uint32(16+len(body)))
	binary.NativeEndian.PutUint16(b[4:], kind)
	return append(b, body...)
}

func TestParseNetlink(t *testing.T) {
	const nested = 0x8000
	tuple := func(kind uint16, src, dst string, sport, dport uint16) []byte {
		a, b := netip.MustParseAddr(src).As4(), netip.MustParseAddr(dst).As4()
		ip := attr(1|nested, slices.Concat(attr(1, a[:]...), attr(2, b[:]...))...)
		pr := attr(2|nested, slices.Concat(attr(1, 6), attr(2, byte(sport>>8), byte(sport)), attr(3, byte(dport>>8), byte(dport)))...)
		return attr(kind|nested, slices.Concat(ip, pr)...)
	}
	count := func(kind uint16, n byte) []byte {
		return attr(kind|nested, slices.Concat(attr(1, 0, 0, 0, 0, 0, 0, 0, 1), attr(2, 0, 0, 0, 0, 0, 0, 0, n))...)
	}
	body := slices.Concat([]byte{2, 0, 0, 0}, tuple(1, "10.0.0.1", "10.0.0.9", 40000, 8080), tuple(2, "10.0.0.2", "10.0.0.1", 80, 40000), attr(3, 0, 0, 0, 0xe), count(9, 40), count(10, 2))
	b := append(message(ctNew, body), message(nlmsgDone, []byte{0, 0, 0, 0})...)
	cs, done, err := parseNetlink(b)
	if err != nil || !done || len(cs) != 1 {
		t.Fatalf("%+v %v %v", cs, done, err)
	}
	if c := cs[0]; c.Protocol != "tcp" || c.From.String() != "10.0.0.1:40000" || c.To.String() != "10.0.0.9:8080" || c.target().String() != "10.0.0.2:80" || c.Bytes != 42 || !c.Answered {
		t.Errorf("%+v", c)
	}
	refused := make([]byte, 4)
	code := int32(-1)
	binary.NativeEndian.PutUint32(refused, uint32(code))
	if _, _, err := parseNetlink(message(nlmsgError, refused)); err == nil {
		t.Error("a refusal is no empty table")
	}
	for i := range b { // cut anywhere: no panic
		_, _, _ = parseNetlink(b[:i])
	}
	if r := dumpRequest(2, 1); len(r) != 20 || r[16] != 2 || binary.NativeEndian.Uint16(r[4:]) != 0x101 || binary.NativeEndian.Uint16(r[6:]) != 0x301 {
		t.Errorf("%x", r)
	}
}

func TestTable(t *testing.T) {
	root := t.TempDir()
	put := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	no := func(context.Context) ([]Conn, error) { return nil, errors.New("not permitted") }
	tb := Table{Root: root, Netlink: no}
	_, _, err := tb.Conns(t.Context())
	if m := tb.Missing(err); err == nil || len(m) != 1 || m[0].ID != "table" {
		t.Errorf("%v %v", err, m)
	}
	put("proc/net/nf_conntrack", proc)
	cs, how, err := tb.Conns(t.Context())
	if err != nil || how != "proc" || len(cs) != 4 {
		t.Errorf("%d %s %v", len(cs), how, err)
	}
	if m := tb.Missing(nil); len(m) != 2 {
		t.Error(m)
	}
	put("proc/sys/net/bridge/bridge-nf-call-iptables", "1\n")
	put("proc/sys/net/netfilter/nf_conntrack_acct", "1\n")
	if m := tb.Missing(nil); len(m) != 0 {
		t.Error(m)
	}
	r := &runs{}
	if err := CountBytes(t.Context(), r, root); err != nil || len(r.calls) != 1 || r.calls[0] != "sysctl -q -w net.netfilter.nf_conntrack_acct=1" {
		t.Error(err, r.calls)
	}
}

type runs struct{ calls []string }

func (r *runs) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, strings.Join(append([]string{name}, args...), " "))
	return nil, nil
}

// TestSniffWithTcpdump lets the real tcpdump read a small capture file with the real filter.
func TestSniffWithTcpdump(t *testing.T) {
	if _, err := exec.LookPath("tcpdump"); err != nil {
		t.Skip("tcpdump is not installed")
	}
	tcp := func(sport, dport uint16, flags byte) []byte {
		b := make([]byte, 20)
		binary.BigEndian.PutUint16(b, sport)
		binary.BigEndian.PutUint16(b[2:], dport)
		b[12], b[13] = 5<<4, flags
		return b
	}
	ip4 := func(src, dst string, body []byte) []byte {
		b := make([]byte, 20)
		b[0], b[8], b[9] = 0x45, 64, 6
		binary.BigEndian.PutUint16(b[2:], uint16(20+len(body)))
		s, d := netip.MustParseAddr(src).As4(), netip.MustParseAddr(dst).As4()
		copy(b[12:], s[:])
		copy(b[16:], d[:])
		return append(b, body...)
	}
	ip6 := func(src, dst string, body []byte) []byte {
		b := make([]byte, 40)
		b[0], b[6], b[7] = 0x60, 6, 64
		binary.BigEndian.PutUint16(b[4:], uint16(len(body)))
		s, d := netip.MustParseAddr(src).As16(), netip.MustParseAddr(dst).As16()
		copy(b[8:], s[:])
		copy(b[24:], d[:])
		return append(b, body...)
	}
	file := make([]byte, 24)
	binary.LittleEndian.PutUint32(file, 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(file[4:], 2)
	binary.LittleEndian.PutUint16(file[6:], 4)
	binary.LittleEndian.PutUint32(file[16:], 65535)
	binary.LittleEndian.PutUint32(file[20:], 101) // raw IP
	for _, p := range [][]byte{
		ip4("10.0.0.1", "10.0.0.2", tcp(40000, 5432, 0x02)), ip4("10.0.0.2", "10.0.0.1", tcp(5432, 40000, 0x12)),
		ip4("10.0.0.1", "10.0.0.2", tcp(40000, 5432, 0x10)), ip6("fd00::1", "fd00::2", tcp(41000, 80, 0xc2)),
	} {
		h := make([]byte, 16)
		binary.LittleEndian.PutUint32(h[8:], uint32(len(p)))
		binary.LittleEndian.PutUint32(h[12:], uint32(len(p)))
		file = append(append(file, h...), p...)
	}
	name := filepath.Join(t.TempDir(), "a.pcap")
	if err := os.WriteFile(name, file, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("tcpdump", "-r", name, "-nn", "-tt", SniffFilter).Output()
	if err != nil {
		t.Skipf("tcpdump cannot read files here: %v", err)
	}
	s := &Sniffer{waiting: map[[2]netip.AddrPort]Conn{}}
	for l := range strings.Lines(string(out)) {
		if c, ok := sniffLine(l); ok {
			s.take(c)
		} else {
			t.Errorf("not understood: %s", l)
		}
	}
	cs, _, _ := s.Drain()
	if len(cs) != 2 {
		t.Fatalf("%+v\n%s", cs, out)
	}
	for _, c := range cs {
		if c.From.Addr().Is4() != c.Answered || c.From.Port() < 40000 {
			t.Errorf("%+v", c)
		}
	}
	if got := strings.Join(SniffArgs(), " "); !strings.HasPrefix(got, "-i any -p -nn -l -tt -s 96 --immediate-mode (ip and") {
		t.Error(got)
	}
}

func box(id, name string, on bool, addrs ...string) Machine {
	n := NIC{Network: "default", Bridge: "virbr0"}
	for _, a := range addrs {
		n.Addresses = append(n.Addresses, netip.MustParseAddr(a))
	}
	return Machine{ID: id, Name: name, On: on, NICs: []NIC{n}}
}

var (
	web  = box("w", "web-1", true, "192.168.122.10", "fe80::1")
	db   = box("d", "db", true, "192.168.122.20")
	gate = netip.MustParseAddr("192.168.122.1")
)

func TestFold(t *testing.T) {
	book := NewBook([]Machine{web, db}, []netip.Addr{gate})
	var f Folder
	conn := func(sport, bytes int, answered bool) Conn {
		return Conn{Protocol: "tcp", From: netip.AddrPortFrom(web.Addresses()[0], uint16(sport)), To: netip.AddrPortFrom(db.Addresses()[0], 5432), Bytes: uint64(bytes), Answered: answered}
	}
	one := func(at time.Duration, cs ...Conn) Flow {
		t.Helper()
		fs := f.Fold(t0.Add(at), cs, book)
		if len(fs) != 1 || fs[0].From != "m:w" || fs[0].To != "m:d" || fs[0].Port != 5432 {
			t.Fatalf("%+v", fs)
		}
		return fs[0]
	}
	if x := one(0, conn(1, 100, false)); x.Conns != 1 || x.Bytes != 0 || x.Unanswered != 1 {
		t.Errorf("first look: %+v", x)
	}
	if x := one(time.Second, conn(1, 150, true), conn(2, 10, true), conn(2, 0, true)); x.Conns != 1 || x.Bytes != 60 || x.Unanswered != -1 {
		t.Errorf("second look: %+v", x)
	}
	if x := one(2*time.Second, conn(1, 20, true)); x.Conns != 1 || x.Bytes != 20 {
		t.Errorf("the same port again: %+v", x)
	}
	// Traffic no machine takes part in, DHCP, multicast.
	out := netip.MustParseAddr("8.8.8.8")
	for _, c := range []Conn{
		{Protocol: "tcp", From: netip.AddrPortFrom(gate, 1), To: netip.AddrPortFrom(out, 443)},
		{Protocol: "udp", From: netip.AddrPortFrom(web.Addresses()[0], 68), To: netip.AddrPortFrom(gate, 67)},
		{Protocol: "udp", From: netip.AddrPortFrom(web.Addresses()[0], 5353), To: netip.MustParseAddrPort("224.0.0.251:5353")},
	} {
		if fs := f.Fold(t0, []Conn{c}, book); len(fs) != 0 {
			t.Errorf("%+v", fs)
		}
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	add := func(at time.Time, from string, port int) {
		s.Add([]Flow{{From: from, To: "m:d", Protocol: "tcp", Port: port, Conns: 1, Bytes: 10, First: at, Last: at}}, map[string]string{"d": "db", "w": "web-1"})
	}
	add(t0.Add(-40*day), "m:w", 1)
	add(t0.Add(-day), "m:w", 5432)
	add(t0, "m:w", 5432)
	if err := s.Save(t0, 28); err != nil {
		t.Fatal(err)
	}
	if s, err = OpenStore(dir); err != nil {
		t.Fatal(err)
	}
	fs, names := s.Between(t0.Add(-100 * day))
	if len(fs) != 1 || fs[0].Conns != 2 || fs[0].Bytes != 20 || !fs[0].First.Equal(t0.Add(-day)) || names["d"] != "db" {
		t.Errorf("%+v %v", fs, names)
	}
	for i := range maxFlows + 500 { // a scan does not fill the disk
		add(t0, "a:"+netip.AddrFrom4([4]byte{9, 9, byte(i >> 8), byte(i)}).String(), 100+i%10)
	}
	if n := len(s.days[t0.Format(dayForm)].flows); n > maxFlows+20 {
		t.Error(n)
	}
	_ = os.WriteFile(filepath.Join(dir, "flows-2026-11-30.json"), []byte("{broken"), 0o600)
	if s, err = OpenStore(dir); err == nil || len(s.days) != 1 {
		t.Errorf("%v %d", err, len(s.days))
	}
}

func TestDecide(t *testing.T) {
	sets := map[string][]virt.FirewallRule{
		"allow": {{Direction: "in", Action: "accept", Protocol: "tcp", Ports: "80-90"}},
		"block": {{Direction: "in", Action: "drop", Protocol: "all", Remote: "10.0.0.0/8"}},
	}
	fw := virt.Firewall{Enabled: true, DefaultIn: "drop", DefaultOut: "accept", ACLs: []string{"allow", "block"},
		Rules: []virt.FirewallRule{{Direction: "in", Action: "accept", Protocol: "tcp", Ports: "22", Remote: "10.0.0.5"}}}
	for _, c := range []struct {
		dir, remote string
		port        int
		allow       bool
		by          string
	}{
		{"in", "10.0.0.5", 22, true, "own"}, {"in", "10.0.0.5", 80, false, "set"}, {"in", "192.0.2.1", 85, true, "set"},
		{"in", "192.0.2.1", 22, false, "default"}, {"out", "10.0.0.5", 80, true, "default"},
	} {
		r := Decide(fw, sets, Packet{c.dir, "tcp", c.port, []netip.Addr{netip.MustParseAddr(c.remote)}})
		if r.Allow != c.allow || r.By != c.by {
			t.Errorf("%+v: %+v", c, r)
		}
	}
}

func flow(from, to string, port int, conns int64) Flow {
	return Flow{From: from, To: to, Protocol: "tcp", Port: port, Conns: conns, First: t0.Add(-10 * 24 * time.Hour), Last: t0}
}

func TestPropose(t *testing.T) {
	fs := []Flow{flow("m:w", "m:d", 5432, 90), flow("host", "m:d", 22, 3), flow("a:203.0.113.5", "m:d", 5433, 1), flow("m:d", "m:w", 80, 5)}
	refused := flow("m:w", "m:d", 9999, 2)
	refused.Unanswered = 2
	fs = append(fs, refused)
	for p := range 40 {
		fs = append(fs, flow("a:198.51.100.7", "m:d", 1000+p, 1))
	}
	p := Propose(db, []Machine{web, db}, fs, virt.Firewall{}, nil, []netip.Addr{gate}, t0)
	if want := "db is reached only by web-1 on tcp 5432; this host on tcp 22; 203.0.113.5 on tcp 5433: allow this and block the rest."; p.Sentence != want {
		t.Error(p.Sentence)
	}
	if len(p.Rules) != 3 || p.Rules[0].Remote != "192.168.122.10" || p.Rules[0].Ports != "5432" || len(p.Skipped) != 41 || len(p.Warnings) != 0 {
		t.Errorf("%+v %d %v", p.Rules, len(p.Skipped), p.Warnings)
	}
	// Many addresses outside are the public.
	fs = nil
	for i := range 12 {
		fs = append(fs, flow("a:"+netip.AddrFrom4([4]byte{9, 9, 9, byte(i)}).String(), "m:w", 443, 1))
	}
	if p = Propose(web, []Machine{web}, fs, virt.Firewall{}, nil, nil, t0); len(p.Rules) != 1 || p.Rules[0].Remote != "" || p.Rules[0].Conns != 12 {
		t.Errorf("%+v", p.Rules)
	}
	old := virt.Firewall{Enabled: true, DefaultIn: "accept", DefaultOut: "drop", Rules: []virt.FirewallRule{{Direction: "out", Action: "accept", Protocol: "all"}}}
	fw, err := Firewall(old, []virt.FirewallRule{p.Rules[0].FirewallRule})
	if err != nil || fw.DefaultIn != "drop" || fw.DefaultOut != "drop" || len(fw.Rules) != 3 || fw.Rules[2].Ports != "68" || len(old.Rules) != 1 {
		t.Errorf("%+v %v", fw, err)
	}
	if _, err := Firewall(old, []virt.FirewallRule{{Direction: "in", Action: "accept", Protocol: "tcp", Ports: "1; reboot"}}); err == nil {
		t.Error("bad ports accepted")
	}
	g, err := Group("x", "vpc", []virt.FirewallRule{{Direction: "in", Action: "accept", Protocol: "tcp", Remote: "10.0.0.5", Ports: "80-90"}})
	if err != nil || !g.DefaultDeny || len(g.Rules) != 2 || g.Rules[1].RemoteCIDR != "10.0.0.5/32" || g.Rules[1].PortMin != 80 || g.Rules[1].PortMax != 90 {
		t.Errorf("%+v %v", g, err)
	}
}

func TestCompile(t *testing.T) {
	tags := []Tag{{ID: "web", Name: "Web", Prefix: "WEB-"}, {ID: "db", Name: "Databases", Machines: []string{"d"}}}
	s := Segment{Tag: "db", Ping: true, Allow: []Allow{{From: "tag:web", Protocol: "tcp", Ports: "5432"}, {From: "10.0.0.0/8", Protocol: "tcp", Ports: "22"}}}
	if err := s.validate(tags); err != nil {
		t.Fatal(err)
	}
	off := box("w2", "web-2", false)
	set, waiting, err := Compile(s, tags, []Machine{db, off, web}, "ab12")
	if err != nil || set.ID != "seg-db-ab12" || !slices.Equal(waiting, []string{"web-2"}) {
		t.Fatalf("%+v %v %v", set, waiting, err)
	}
	want := []virt.FirewallRule{dhcpRule, pingRule,
		{Direction: "in", Action: "accept", Protocol: "tcp", Remote: "192.168.122.10", Ports: "5432", Comment: "tag Web"},
		{Direction: "in", Action: "accept", Protocol: "tcp", Remote: "10.0.0.0/8", Ports: "22"}}
	if !slices.Equal(set.Rules, want) {
		t.Errorf("%+v", set.Rules)
	}
	for _, bad := range []Allow{{From: "tag:none", Protocol: "tcp"}, {From: "me", Protocol: "tcp"}, {From: "any", Protocol: "tcp", Ports: "0"}, {From: "any", Protocol: "gre"}, {From: "", Protocol: "tcp"}} {
		x := Segment{Tag: "db", Allow: []Allow{bad}}
		if x.validate(tags) == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// ---- The manager against a pretended host -------------------------------------------------------

type world struct {
	ms     []Machine
	fws    map[string]virt.Firewall
	acls   map[string]netacl.ACL
	refuse error
	groups map[string]string
}

func (w *world) Machines(context.Context) ([]Machine, error) { return slices.Clone(w.ms), nil }
func (w *world) HostAddresses() []netip.Addr                 { return []netip.Addr{gate} }
func (w *world) Counters(context.Context) ([]Counter, error) { return nil, nil }
func (w *world) Firewall(id string) (virt.Firewall, error) {
	fw, ok := w.fws[id]
	if !ok {
		fw = virt.Firewall{DefaultIn: "accept", DefaultOut: "accept", Rules: []virt.FirewallRule{}}
	}
	fw.Adapters = []string{"52:54:00:00:00:01"}
	return fw, nil
}
func (w *world) SetFirewall(id string, fw virt.Firewall) (virt.FirewallResult, error) {
	if w.refuse != nil && fw.Enabled {
		return virt.FirewallResult{}, w.refuse
	}
	for _, a := range fw.ACLs {
		if _, ok := w.acls[a]; !ok {
			return virt.FirewallResult{}, errors.New("no rule set " + a)
		}
	}
	if w.fws[id] = fw; !fw.Enabled {
		delete(w.fws, id)
	}
	return virt.FirewallResult{}, nil
}
func (w *world) Sets() []netacl.ACL {
	out := []netacl.ACL{}
	for _, a := range w.acls {
		out = append(out, a)
	}
	return out
}
func (w *world) SaveSet(a netacl.ACL) error { w.acls[a.ID] = a; return a.Validate() }
func (w *world) DropSet(_ context.Context, id string) error {
	for _, fw := range w.fws {
		if slices.Contains(fw.ACLs, id) {
			return errors.New("in use")
		}
	}
	delete(w.acls, id)
	return nil
}
func (w *world) Ports(id string) []sdn.Port { return []sdn.Port{{ID: "p-" + id, VMUUID: id}} }
func (w *world) AddGroup(_ context.Context, g sdn.SecurityGroup, port string) error {
	w.groups[g.ID] = port
	return nil
}
func (w *world) DropGroup(_ context.Context, id, _ string) error { delete(w.groups, id); return nil }

func newManager(t *testing.T) (*Manager, *world, *time.Time, string) {
	t.Helper()
	dir := t.TempDir()
	w := &world{ms: []Machine{web, db}, fws: map[string]virt.Firewall{}, acls: map[string]netacl.ACL{}, groups: map[string]string{}}
	m, err := Open(dir, w, &runs{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := t0
	m.now, m.Mark = func() time.Time { return now }, "ab12"
	m.Table = Table{Root: dir, Netlink: func(context.Context) ([]Conn, error) { return ParseProc(strings.NewReader(proc)) }}
	if err := m.Sample(t.Context()); err != nil {
		t.Fatal(err)
	}
	return m, w, &now, dir
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSegmentLife(t *testing.T) {
	m, w, now, dir := newManager(t)
	ctx := t.Context()
	must(t, m.SaveTag(ctx, Tag{ID: "web", Name: "Web", Prefix: "web-"}))
	must(t, m.SaveTag(ctx, Tag{ID: "db", Name: "DB", Machines: []string{"d"}}))
	must(t, m.SaveSegment(ctx, Segment{Tag: "db", Allow: []Allow{{From: "10.0.0.0/8", Protocol: "tcp"}}, Ping: true}, false))
	if len(w.fws)+len(w.acls) != 0 {
		t.Fatal("watching changed a firewall")
	}
	if bs, err := m.Blocked("db"); err != nil || len(bs) != 1 || bs[0].Port != 5432 {
		t.Fatalf("%+v %v", bs, err)
	}
	var would *WouldBlockError
	if err := m.Enforce(ctx, "db", false); !errors.As(err, &would) || len(w.fws) != 0 {
		t.Fatalf("in force without showing what it blocks: %v", err)
	}
	d, err := m.ProposeSegment("db", 7)
	must(t, err)
	if len(d.Segment.Allow) != 1 || d.Segment.Allow[0] != (Allow{From: "tag:web", Protocol: "tcp", Ports: "5432"}) {
		t.Fatalf("%+v", d)
	}
	must(t, m.SaveSegment(ctx, d.Segment, false))
	must(t, m.Enforce(ctx, "db", false))
	if fw := w.fws["d"]; !fw.Enabled || fw.DefaultIn != "drop" || !slices.Equal(fw.ACLs, []string{"seg-db-ab12"}) {
		t.Fatalf("%+v", fw)
	}
	if o := m.Overview(); o.Trial == nil || o.Trial.Seconds != TrialSeconds || o.Trial.Undo != nil {
		t.Errorf("%+v", o.Trial)
	}

	// Nobody keeps it, and the daemon was restarted meanwhile: all is as before.
	m2, err := Open(dir, w, &runs{}, nil)
	must(t, err)
	m2.now, m2.Mark = m.now, m.Mark
	m2.endOverdue(ctx, *now)
	if w.fws["d"].Enabled == false {
		t.Fatal("undone too early")
	}
	*now = now.Add(TrialSeconds*time.Second + time.Second)
	m2.endOverdue(ctx, *now)
	if len(w.fws)+len(w.acls) != 0 || m2.state().Trial != nil || m2.state().Segments[0].Mode != Watching {
		t.Fatalf("%+v %+v %+v", w.fws, w.acls, m2.state())
	}

	// Kept: a new machine with the tag is let in by itself, and one that loses it gets out.
	m = m2
	_, err = m.look(ctx)
	must(t, err)
	must(t, m.Enforce(ctx, "db", true))
	must(t, m.EndTrial(ctx, true))
	if m.EndTrial(ctx, true) == nil {
		t.Error("kept twice")
	}
	w.ms = append(w.ms, box("w2", "web-2", true, "192.168.122.11"))
	must(t, m.reconcile(ctx))
	if rs := w.acls["seg-db-ab12"].Rules; len(rs) != 4 || rs[3].Remote != "192.168.122.11" {
		t.Errorf("%+v", rs)
	}
	w.ms[2] = box("w2", "web-2", false) // off: keeps its rule
	must(t, m.reconcile(ctx))
	if len(w.acls["seg-db-ab12"].Rules) != 4 {
		t.Error("a machine that is off lost its rule")
	}
	if err := m.DeleteTag("web"); !errors.Is(err, ErrConflict) {
		t.Error(err)
	}
	must(t, m.DeleteSegment(ctx, "db"))
	if len(w.fws)+len(w.acls) != 0 {
		t.Errorf("left behind: %+v %+v", w.fws, w.acls)
	}
}

func TestSegmentRefused(t *testing.T) {
	m, w, _, _ := newManager(t)
	ctx := t.Context()
	must(t, m.SaveTag(ctx, Tag{ID: "db", Name: "DB", Machines: []string{"d"}}))
	must(t, m.SaveSegment(ctx, Segment{Tag: "db"}, false))
	w.refuse = errors.New("no nwfilter driver")
	if err := m.Enforce(ctx, "db", true); err == nil || !strings.Contains(err.Error(), "nwfilter") {
		t.Error(err)
	}
	if st := m.state(); st.Trial != nil || st.Segments[0].Mode != Watching || len(st.Before) != 0 || len(w.acls) != 0 {
		t.Errorf("half done: %+v %+v", st, w.acls)
	}
}

func TestApplyProposal(t *testing.T) {
	m, w, now, _ := newManager(t)
	ctx := t.Context()
	own := virt.Firewall{Enabled: true, DefaultIn: "accept", DefaultOut: "accept", Rules: []virt.FirewallRule{{Direction: "in", Action: "drop", Protocol: "tcp", Ports: "23"}}}
	w.fws["d"] = own
	p, err := m.Propose("d", 7)
	must(t, err)
	if len(p.Rules) != 2 || len(p.Warnings) != 1 {
		t.Fatalf("%+v", p)
	}
	rules := []virt.FirewallRule{p.Rules[0].FirewallRule}
	must(t, m.Apply(ctx, "d", rules, ""))
	if fw := w.fws["d"]; fw.DefaultIn != "drop" || len(fw.Rules) != 3 || fw.Rules[0].Ports != "23" {
		t.Errorf("%+v", fw)
	}
	if err := m.Apply(ctx, "w", rules, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("two trials at once: %v", err)
	}
	*now = now.Add(time.Hour)
	if err := m.EndTrial(ctx, true); !errors.Is(err, ErrConflict) {
		t.Errorf("kept after the time was over: %v", err)
	}
	m.endOverdue(ctx, *now)
	if fw := w.fws["d"]; fw.DefaultIn != "accept" || len(fw.Rules) != 1 {
		t.Errorf("%+v", fw)
	}
	must(t, m.Apply(ctx, "d", rules, "p-d"))
	if len(w.groups) != 1 {
		t.Error(w.groups)
	}
	must(t, m.EndTrial(ctx, false))
	if len(w.groups) != 0 {
		t.Error(w.groups)
	}
	if m.Apply(ctx, "d", nil, "") == nil || m.Apply(ctx, "d", rules, "p-w") == nil {
		t.Error("accepted")
	}
}

func TestExplain(t *testing.T) {
	outsideNet := netip.MustParsePrefix("192.168.122.0/24")
	base := func() Facts {
		return Facts{Machines: []Machine{web, db}, Networks: []netfwd.Net{{Name: "default", Bridge: "virbr0", Mode: "nat", Active: true, Subnets: []netip.Prefix{outsideNet}}},
			Firewalls: map[string]virt.Firewall{"w": {}, "d": {}}, Guest: &admin.Firewall{Tool: "ufw"}, Host: &admin.Firewall{}, Now: t0}
	}
	fwd := netfwd.View{Forward: netfwd.Forward{Network: "default", Protocol: "tcp", HostPort: "8080", Machine: "w", Port: 80, From: []string{"10.0.0.0/8"}}}
	for name, c := range map[string]struct {
		q       Question
		change  func(f *Facts)
		verdict string
		says    string
	}{
		"free":      {Question{"w", "d", "tcp", 5432}, func(*Facts) {}, "open", "Nothing stops tcp 5432 from web-1 to db."},
		"off":       {Question{"w", "d", "tcp", 5432}, func(f *Facts) { d := db; d.On = false; f.Machines = []Machine{web, d} }, "blocked", "db is off."},
		"noaddress": {Question{"w", "d", "tcp", 5432}, func(f *Facts) { f.Machines = []Machine{web, box("d", "db", true)} }, "blocked", "db has no address"},
		"own rule": {Question{"w", "d", "tcp", 5432}, func(f *Facts) {
			f.Firewalls["d"] = virt.Firewall{Enabled: true, Rules: []virt.FirewallRule{{Direction: "in", Action: "drop", Protocol: "tcp"}}}
		}, "blocked", "Rule 1 of the firewall of db blocks tcp 5432."},
		"out": {Question{"w", "d", "tcp", 5432}, func(f *Facts) { f.Firewalls["w"] = virt.Firewall{Enabled: true, DefaultOut: "drop"} }, "blocked", "The firewall of web-1 lets nothing leave it"},
		"segment": {Question{"w", "d", "tcp", 22}, func(f *Facts) {
			f.Firewalls["d"] = virt.Firewall{Enabled: true, DefaultIn: "drop", ACLs: []string{"seg-db-ab12"}}
		}, "blocked", "The segment that protects db does not allow tcp 22"},
		"guest":      {Question{"w", "d", "tcp", 5432}, func(f *Facts) { f.Guest = &admin.Firewall{Tool: "ufw", Active: true, Default: "deny"} }, "blocked", "The firewall inside db (ufw) does not let tcp 5432 in."},
		"guest dark": {Question{"w", "d", "tcp", 5432}, func(f *Facts) { f.Guest, f.GuestWhy = nil, "no agent" }, "unknown", "some parts could not be checked"},
		"nat":        {Question{"outside", "w", "tcp", 80}, func(*Facts) {}, "blocked", "web-1 is behind the NAT network default, and no port forward leads to tcp 80."},
		"forward":    {Question{"10.1.1.1", "w", "tcp", 80}, func(f *Facts) { f.Forwards = []netfwd.View{fwd} }, "open", "Nothing stops"},
		"stranger":   {Question{"203.0.113.1", "w", "tcp", 80}, func(f *Facts) { f.Forwards = []netfwd.View{fwd} }, "blocked", "lets only 10.0.0.0/8 in"},
		"stopped":    {Question{"w", "d", "tcp", 80}, func(f *Facts) { f.Networks[0].Active = false; f.Machines[0].NICs = nil }, "blocked", "web-1 has no network adapter."},
	} {
		f := base()
		f.Machines = slices.Clone(f.Machines)
		c.change(&f)
		a, err := Explain(c.q, f)
		if err != nil || a.Verdict != c.verdict || !strings.Contains(a.Sentence, c.says) || a.Verdict == "blocked" && a.Fix == "" {
			t.Errorf("%s: %+v %v", name, a, err)
		}
	}
	for _, q := range []Question{{"w", "w", "tcp", 1}, {"w", "d", "gre", 0}, {"w", "d", "tcp", 0}, {"w", "x;y", "tcp", 1}} {
		if _, err := Explain(q, base()); err == nil {
			t.Errorf("%+v accepted", q)
		}
	}
}
