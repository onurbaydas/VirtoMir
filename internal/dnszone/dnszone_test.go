package dnszone

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestValidate(t *testing.T) {
	c := Config{Enabled: true, Zone: " VMs.Example.com. ", Listen: []string{"127.0.0.1"}, Transfer: []string{"10.0.0.5", "192.168.1.9/24"}}
	if err := c.Validate(); err != nil || c.Zone != "vms.example.com" || c.TTL != 60 || c.Transfer[0] != "10.0.0.5/32" || c.Transfer[1] != "192.168.1.0/24" {
		t.Errorf("%+v %v", c, err)
	}
	for name, bad := range map[string]Config{
		"no zone":     {Enabled: true, Listen: []string{"127.0.0.1"}},
		"one label":   {Zone: "local"},
		"no listen":   {Enabled: true, Zone: "a.b"},
		"everywhere":  {Zone: "a.b", Listen: []string{"0.0.0.0"}},
		"TTL":         {TTL: 100000},
		"transfer to": {Transfer: []string{"all"}},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"Web 01": "web-01", "ş_db.lan": "db-lan", "---": "", strings.Repeat("a", 62) + "--b": strings.Repeat("a", 62)} {
		if got := Name(in); got != want {
			t.Errorf("%q = %q", in, got)
		}
	}
	if got := ReverseName(netip.MustParseAddr("192.168.1.9")); got != "9.1.168.192.in-addr.arpa." {
		t.Error(got)
	}
	if got := ReverseName(netip.MustParseAddr("2001:db8::1")); !strings.HasPrefix(got, "1.0.0.0.") || !strings.HasSuffix(got, "8.b.d.0.1.0.0.2.ip6.arpa.") {
		t.Error(got)
	}
}

// freePort is free for TCP and for UDP, and outside the range other programs are given ports
// from: one of those could take it before the server does.
func freePort(t *testing.T) int {
	for range 50 {
		port := 20000 + rand.IntN(10000)
		at := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		l, err := net.Listen("tcp", at)
		if err != nil {
			continue
		}
		l.Close()
		if u, err := net.ListenPacket("udp", at); err == nil {
			u.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func server(t *testing.T) (*Server, string) {
	hosts := []Host{{Name: "Web 01", Addresses: []netip.Addr{netip.MustParseAddr("10.0.0.7"), netip.MustParseAddr("fd00::7")}}, {Name: "ns", Addresses: []netip.Addr{netip.MustParseAddr("10.6.6.6")}}}
	for i := range 40 { // one name with too many addresses for UDP
		hosts = append(hosts, Host{Name: "many", Addresses: []netip.Addr{netip.AddrFrom4([4]byte{10, 1, 0, byte(i)})}})
	}
	s := &Server{Path: filepath.Join(t.TempDir(), "dns.json"), Log: slog.New(slog.DiscardHandler), Port: freePort(t),
		Hosts: func(context.Context, Config) ([]Host, error) { return hosts, nil }}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConfig(t.Context(), Config{Enabled: true, Zone: "vms.example.com", Listen: []string{"127.0.0.1"}, Transfer: []string{"127.0.0.1"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.listen(Config{}) })
	if st := s.Status(); len(st.Errors) > 0 || len(st.Running) != 1 || st.Names != 2 {
		t.Fatalf("%+v", st)
	}
	return s, net.JoinHostPort("127.0.0.1", strconv.Itoa(s.Port))
}

func ask(t *testing.T, network, at, name string, kind dnsmessage.Type) dnsmessage.Message {
	t.Helper()
	q, _ := (&dnsmessage.Message{Header: dnsmessage.Header{ID: 7}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: kind, Class: dnsmessage.ClassINET}}}).Pack()
	c, err := net.Dial(network, at)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 65535)
	n := 0
	if network == "udp" {
		_, _ = c.Write(q)
		n, err = c.Read(buf)
	} else {
		_, _ = c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...))
		if _, err = io.ReadFull(c, buf[:2]); err == nil {
			n, err = io.ReadFull(c, buf[:binary.BigEndian.Uint16(buf)])
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	var m dnsmessage.Message
	if err := m.Unpack(buf[:n]); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAnswers(t *testing.T) {
	s, at := server(t)
	m := ask(t, "udp", at, "WEB-01.vms.example.com.", dnsmessage.TypeA)
	if !m.Authoritative || len(m.Answers) != 1 || m.Answers[0].Body.(*dnsmessage.AResource).A != [4]byte{10, 0, 0, 7} {
		t.Errorf("%+v", m)
	}
	if m := ask(t, "udp", at, "7.0.0.10.in-addr.arpa.", dnsmessage.TypePTR); len(m.Answers) != 1 {
		t.Errorf("reverse: %+v", m)
	}
	if m := ask(t, "udp", at, "nobody.vms.example.com.", dnsmessage.TypeA); m.RCode != dnsmessage.RCodeNameError || len(m.Authorities) != 1 {
		t.Errorf("unknown name: %+v", m)
	}
	if m := ask(t, "udp", at, "web-01.vms.example.com.", dnsmessage.TypeMX); m.RCode != 0 || len(m.Answers) != 0 || len(m.Authorities) != 1 {
		t.Errorf("a name without that record: %+v", m)
	}
	if m := ask(t, "udp", at, "www.example.org.", dnsmessage.TypeA); m.RCode != dnsmessage.RCodeRefused {
		t.Errorf("another zone: %+v", m)
	}
	if m := ask(t, "udp", at, "many.vms.example.com.", dnsmessage.TypeA); !m.Truncated {
		t.Error("a long answer over UDP")
	}
	if m := ask(t, "tcp", at, "many.vms.example.com.", dnsmessage.TypeA); len(m.Answers) != 40 {
		t.Errorf("over TCP: %d", len(m.Answers))
	}
	if m := ask(t, "tcp", at, "vms.example.com.", typeAXFR); len(m.Answers) != 2+1+2+40+1 {
		t.Errorf("transfer: %d records", len(m.Answers))
	}
	c := s.Config()
	c.Transfer = nil
	if err := s.SetConfig(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if m := ask(t, "tcp", at, "vms.example.com.", typeAXFR); m.RCode != dnsmessage.RCodeRefused {
		t.Error("anybody may copy the zone")
	}
	// The serial moves only with the names.
	was := s.Status().Serial
	s.refresh(t.Context())
	if s.Status().Serial != was {
		t.Error("the serial changed for nothing")
	}
	s.Hosts = func(context.Context, Config) ([]Host, error) { return nil, errors.New("libvirt is away") }
	s.refresh(t.Context())
	if m := ask(t, "udp", at, "web-01.vms.example.com.", dnsmessage.TypeA); len(m.Answers) != 1 {
		t.Error("the names are gone while libvirt restarts")
	}
}

func TestGarbage(t *testing.T) {
	z := build(Config{Zone: "a.b", TTL: 60}, nil, 1)
	for _, q := range [][]byte{nil, {1}, make([]byte, 12), append(make([]byte, 5), 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff)} {
		_ = z.respond(q, true, 512)
	}
}

func TestDig(t *testing.T) {
	dig, err := exec.LookPath("dig")
	if err != nil {
		t.Skip("no dig")
	}
	_, at := server(t)
	_, port, _ := net.SplitHostPort(at)
	run := func(args ...string) string {
		out, err := exec.Command(dig, append([]string{"@127.0.0.1", "-p", port, "+tries=1", "+time=3"}, args...)...).CombinedOutput()
		if err != nil {
			t.Errorf("dig %v: %s", args, out)
		}
		return string(out)
	}
	if out := run("+short", "web-01.vms.example.com", "AAAA"); strings.TrimSpace(out) != "fd00::7" {
		t.Error(out)
	}
	if out := run("+short", "-x", "10.0.0.7"); strings.TrimSpace(out) != "web-01.vms.example.com." {
		t.Error(out)
	}
	if out := run("+short", "many.vms.example.com", "A"); strings.Count(out, "10.1.0.") != 40 {
		t.Error(out)
	}
	if out := run("vms.example.com", "AXFR"); !strings.Contains(out, "XFR size: 46 records") {
		t.Error(out)
	}
}
