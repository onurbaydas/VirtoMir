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

const aMachine = "11111111-2222-3333-4444-555555555555"

func database() Service {
	return Service{ID: "0a1b2c3d", Name: "Shop's\ndatabase", Server: "ssh-aaaaaaaa", Port: 5432, Balance: "spare", Backends: []Backend{{Address: "10.0.0.5", Port: 5432}, {Address: "db2.example.com", Port: 5433}},
		Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}}
}

func TestBalanceConfig(t *testing.T) {
	a := database()
	b := Service{ID: "0a1b2c3e", Name: "Game", Port: 27015, Balance: "address", Tell: true, Backends: []Backend{{Address: "fd00::7", Port: 27015}}}
	golden(t, "haproxy.cfg", balanceConfig([]Service{a, b}))
}

func TestPairConfig(t *testing.T) {
	a, b := "ssh-aaaaaaaa", "ssh-bbbbbbbb"
	db, dns := database(), Service{ID: "0a1b2c3f", Name: "DNS", Server: a, Port: 53, Protocol: "udp", Once: true, Balance: "least", Backends: []Backend{{Address: "10.0.0.5", Port: 53}, {Address: "fd00::7", Port: 53}},
		Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, Partner: b, Address: "10.0.0.3"}
	game := Service{ID: "0a1b2c40", Name: "Game", Server: a, Port: 27015, Protocol: "udp", Balance: "spare", Backends: []Backend{{Address: "10.0.0.5", Port: 1}, {Address: "10.0.0.6", Port: 1}}}
	golden(t, "balance-udp.conf", udpConfig([]Service{dns, game}))
	f := Float{Address: netip.MustParseAddr("10.0.0.3"), Router: 86, Ends: [2]FloatEnd{{a, netip.MustParseAddr("10.0.0.1"), 24, "eth0"}, {b, netip.MustParseAddr("10.0.0.2"), 24, "ens3"}}}
	golden(t, "vrrp.conf", floatConfig(a, []Float{f}, []string{udpUnit}))
	all := []Service{db, dns, game}
	first, second := servesOn(a, all, []Float{f}), servesOn(b, all, []Float{f})
	if got := strings.Join(first.units, " "); got != balanceUnit+" "+udpUnit+" "+floatUnit {
		t.Error(got)
	}
	// The second has only what the two share.
	if strings.Join(second.units, " ") != udpUnit+" "+floatUnit || strings.Join(second.ports, " ") != "53/udp" || strings.Join(second.peers, " ") != "10.0.0.1" || !strings.Contains(second.in, "priority 100") {
		t.Errorf("%+v", second)
	}
}

func TestServiceCheck(t *testing.T) {
	good := func() Service { s := database(); s.Name = "Database"; return s }
	s := good()
	if s.Balance = ""; s.Check() != nil || s.Balance != "round" {
		t.Errorf("%+v", s)
	}
	for what, f := range map[string]func(*Service){
		"name":    func(s *Service) { s.Name = "a\nb" },
		"server":  func(s *Service) { s.Server = "" },
		"port":    func(s *Service) { s.Port = 70000 },
		"balance": func(s *Service) { s.Balance = "random\n" },
		"none":    func(s *Service) { s.Backends = nil },
		"address": func(s *Service) { s.Backends[0].Address = "10.0.0.5 check" },
		"machine": func(s *Service) { s.Backends[0].Machine = "x" },
		"twice":   func(s *Service) { s.Backends[1] = s.Backends[0] },
		"tls":     func(s *Service) { s.Backends[0].TLS = true },
		"allow":   func(s *Service) { s.Allow = []netip.Prefix{{}} },
		"id":      func(s *Service) { s.ID = "../x" },
		"proto":   func(s *Service) { s.Protocol = "sctp" },
		"tell":    func(s *Service) { s.Protocol, s.Tell = "udp", true },
		"partner": func(s *Service) { s.Partner = "ssh-bbbbbbbb" },
		"itself":  func(s *Service) { s.Partner, s.Address = s.Server, "10.0.0.3" },
		"shared":  func(s *Service) { s.Partner, s.Address = "ssh-bbbbbbbb", "10.0.0.3/24" },
	} {
		s := good()
		f(&s)
		if s.Check() == nil {
			t.Errorf("%s was taken", what)
		}
	}
}

func TestServiceLife(t *testing.T) {
	a := "ssh-aaaaaaaa"
	f := fakes{a: {}}
	m, ctx := manager(t, f), t.Context()
	at := "10.0.0.9"
	m.o.MachineAddress = func(string) (string, error) { return at, nil }
	s := Service{Name: "Database", Server: a, Port: 5432, Backends: []Backend{{Machine: aMachine, Port: 5432}}}
	if err := m.SaveService(ctx, s, io.Discard); err != nil {
		t.Fatal(err)
	}
	if in := f[a].in[0]; !strings.Contains(in, "server s1 10.0.0.9:5432") || !strings.Contains(in, "\n@@/etc/systemd/system/virtomir-balance.service\n") {
		t.Error(in)
	}
	for what, x := range map[string]Service{
		"its own port":     {Name: "B", Server: a, Port: 5432, Backends: []Backend{{Address: "10.0.0.1", Port: 1}}},
		"another's port":   {Name: "B", Server: a, Port: 22100, Backends: []Backend{{Address: "10.0.0.1", Port: 1}}},
		"a call to itself": {Name: "B", Server: a, Port: 99, Backends: []Backend{{Address: "192.0.2.7", Port: 99}}},
	} {
		if err := m.SaveService(ctx, x, io.Discard); err == nil {
			t.Errorf("%s was taken", what)
		}
	}
	m.followServices(ctx)
	if len(f[a].in) != 1 {
		t.Error("written again without a change")
	}
	at = "10.0.0.10"
	m.followServices(ctx)
	if got := m.State().Services; len(f[a].in) != 2 || got[0].Backends[0].Address != at {
		t.Errorf("%+v", got)
	}
	id := m.State().Services[0].ID
	f[a].broken = "try"
	if err := m.DeleteService(ctx, id, false, io.Discard); err == nil || len(m.State().Services) != 1 {
		t.Error("forgotten while the server has it")
	}
	if err := m.DeleteService(ctx, id, true, io.Discard); err != nil || len(m.State().Services) != 0 {
		t.Error(err)
	}
}

// TestLiveBalance needs a podman container with systemd: VIRTOMIR_LIVE_BALANCE=<container>.
func TestLiveBalance(t *testing.T) {
	name := os.Getenv("VIRTOMIR_LIVE_BALANCE")
	if name == "" {
		t.Skip("VIRTOMIR_LIVE_BALANCE is not set")
	}
	const a = "ssh-aaaaaaaa"
	h, ctx := podHost{name}, t.Context()
	do := func(s string) string {
		t.Helper()
		out, err := admin.Script(ctx, h, nil, s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return strings.TrimSpace(string(out))
	}
	// Two servers that say who they are.
	run := func(n string) {
		do(`systemctl reset-failed one` + n + ` 2>/dev/null; systemd-run -q --unit=one` + n + ` systemd-socket-activate -l 127.0.0.1:900` + n + ` --inetd -a /bin/echo ` + n)
	}
	do(`systemctl stop one1 one2 2>/dev/null; true`)
	run("1")
	run("2")
	m := must(Open("", Options{Servers: podServers{a: h}}))
	var said bytes.Buffer
	s := Service{Name: "Test", Server: a, Port: 7000, Backends: []Backend{{Address: "127.0.0.1", Port: 9001}, {Address: "127.0.0.1", Port: 9002}}}
	save := func() {
		t.Helper()
		if err := m.SaveService(ctx, s, &said); err != nil {
			t.Fatalf("%v\n%s", err, said.String())
		}
		if s.ID == "" {
			s.ID = m.State().Services[0].ID
		}
	}
	ask := func(port, n string) string {
		out, _ := exec.Command("podman", "exec", name, "bash", "-c", `for i in $(seq `+n+`); do exec 3<>/dev/tcp/127.0.0.1/`+port+` && timeout 2 cat <&3; exec 3>&-; done`).Output()
		return strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "")
	}
	save()
	if got := ask("7000", "4"); strings.Count(got, "1") != 2 || strings.Count(got, "2") != 2 {
		t.Errorf("in turn: %q", got)
	}
	s.Balance = "spare"
	save()
	if got := ask("7000", "3"); got != "111" {
		t.Errorf("the first: %q", got)
	}
	do(`systemctl stop one1`)
	time.Sleep(10 * time.Second)
	if got := ask("7000", "3"); got != "222" {
		t.Errorf("the spare: %q", got)
	}
	st := must(m.ServicesUp(ctx, a)).Services[s.ID]
	if len(st.Backends) != 2 || st.Backends[0].Up || st.Backends[0].Why == "" || !st.Backends[1].Up || st.SentBytes == 0 {
		t.Errorf("%+v", st)
	}
	run("1")
	time.Sleep(7 * time.Second)
	if got := ask("7000", "2"); got != "11" {
		t.Errorf("back again: %q", got)
	}
	// Another service beside it, and one that nobody here may use.
	other := Service{Name: "Other", Server: a, Port: 7001, Allow: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, Backends: []Backend{{Address: "127.0.0.1", Port: 9002}}}
	if err := m.SaveService(ctx, other, &said); err != nil {
		t.Fatal(err)
	}
	if got := ask("7001", "1") + ask("7000", "1"); got != "1" {
		t.Errorf("who may come in: %q", got)
	}
	if st := must(m.ServicesUp(ctx, a)).Services; st[m.State().Services[1].ID].Refused == 0 {
		t.Errorf("%+v", st)
	}
	for len(m.State().Services) > 0 {
		if err := m.DeleteService(ctx, m.State().Services[0].ID, false, &said); err != nil {
			t.Fatal(err)
		}
	}
	if left := do(`ls /etc/virtomir-balance* /etc/systemd/system/virtomir-bal* /run/virtomir-balance 2>/dev/null; ss -Htln 'sport = :7000'; true`); left != "" {
		t.Errorf("left: %s", left)
	}
	do(`systemctl stop one1 one2`)
}

// TestLivePair: two servers share an address, for a TCP and a UDP service, and the second takes
// over. It needs three podman containers with systemd, of which the third is behind and in front of
// them: VIRTOMIR_LIVE_PAIR="<first> <second> <third>". The first may be Debian and the second Fedora.
func TestLivePair(t *testing.T) {
	names := strings.Fields(os.Getenv("VIRTOMIR_LIVE_PAIR"))
	if len(names) != 3 {
		t.Skip("VIRTOMIR_LIVE_PAIR is not set")
	}
	ctx, srv := t.Context(), podServers{"ssh-aaaaaaaa": {names[0]}, "ssh-bbbbbbbb": {names[1]}}
	do := func(n int, s string, args ...string) string {
		t.Helper()
		out, err := admin.Script(ctx, podHost{names[n]}, nil, s, args...)
		if err != nil {
			t.Fatalf("%s: %s: %v", names[n], s, err)
		}
		return strings.TrimSpace(string(out))
	}
	own := netip.MustParseAddr(do(2, `ip -4 -o addr show dev eth0 | awk '{split($4,a,"/"); print a[1]; exit}'`))
	x := own.As4()
	x[3] = 222
	shared := netip.AddrFrom4(x).String()
	do(2, `systemctl stop tcp1 udp1 udp2 2>/dev/null; systemctl reset-failed 2>/dev/null
systemd-run -q --unit=tcp1 systemd-socket-activate -l 9001 --inetd -a /bin/echo hello
for i in 1 2; do systemd-run -q --expand-environment=no --unit=udp$i perl -MIO::Socket::INET -e '$s=IO::Socket::INET->new(LocalPort=>"900$ARGV[0]",Proto=>"udp") or die; while($s->recv($m,99)){$s->send("$ARGV[0]")}' $i; done`)
	tcp := func() string {
		return do(2, `timeout 3 bash -c 'exec 3<>/dev/tcp/$0/7000 && cat <&3' "$1" 2>/dev/null; true`, shared)
	}
	udp := func() string {
		return do(2, `for i in 1 2 3 4; do timeout 4 perl -MIO::Socket::INET -e '$s=IO::Socket::INET->new(PeerAddr=>"$ARGV[0]:7000",Proto=>"udp"); $s->send("x"); $s->recv($m,9); print $m' "$1"; done; true`, shared)
	}
	m := must(Open("", Options{Servers: srv}))
	var said bytes.Buffer
	back := func(ports ...int) (l []Backend) {
		for _, p := range ports {
			l = append(l, Backend{Address: own.String(), Port: p})
		}
		return l
	}
	pair := Service{Server: "ssh-aaaaaaaa", Partner: "ssh-bbbbbbbb", Address: shared, Port: 7000}
	for _, s := range []Service{{Name: "TCP", Backends: back(9001)}, {Name: "UDP", Protocol: "udp", Once: true, Backends: back(9001, 9002)}} {
		s.Server, s.Partner, s.Address, s.Port = pair.Server, pair.Partner, pair.Address, pair.Port
		start := time.Now()
		if err := m.SaveService(ctx, s, &said); err != nil {
			t.Fatalf("%v\n%s", err, said.String())
		}
		t.Logf("%s: %v", s.Name, time.Since(start))
	}
	holder := func() string {
		var l []string
		for _, id := range []string{"ssh-aaaaaaaa", "ssh-bbbbbbbb"} {
			if st, err := m.ServicesUp(ctx, id); err != nil {
				l = append(l, err.Error())
			} else if len(st.Has) > 0 {
				l = append(l, id)
			}
		}
		return strings.Join(l, " ")
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		start := time.Now()
		for !ok() {
			if time.Since(start) > 20*time.Second {
				t.Fatalf("%s: not after 20 s (%s)\n%s", what, holder(), do(1, `journalctl -u virtomir-vrrp -n 15 --no-pager -o cat`))
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Logf("%s after %v", what, time.Since(start).Round(time.Second/10))
	}
	until("one has it", func() bool { return !strings.Contains(holder(), " ") && holder() != "" })
	first := 0
	if holder() == "ssh-bbbbbbbb" {
		first = 1
	}
	until("TCP answers", func() bool { return tcp() == "hello" })
	if got := udp(); strings.Count(got, "1") != 2 || strings.Count(got, "2") != 2 {
		t.Errorf("UDP in turn: %q", got)
	}
	do(first, `systemctl stop virtomir-balance`)
	until("the other took over", func() bool {
		return strings.HasSuffix(holder(), []string{"ssh-bbbbbbbb", "ssh-aaaaaaaa"}[first]) && tcp() == "hello"
	})
	if got := udp(); len(got) != 4 {
		t.Errorf("UDP after the change: %q", got)
	}
	do(first, `systemctl start virtomir-balance`)
	time.Sleep(6 * time.Second)
	if holder() != []string{"ssh-bbbbbbbb", "ssh-aaaaaaaa"}[first] {
		t.Errorf("the address went back without need: %s", holder())
	}
	do(2, `systemctl stop udp1`)
	_ = udp()
	if got := udp(); strings.Trim(got, "2") != "" || len(got) < 3 {
		t.Errorf("UDP with one of two: %q", got)
	}
	// An address somebody has is refused.
	bad := Service{Name: "Bad", Server: pair.Server, Partner: pair.Partner, Address: own.String(), Port: 7005, Backends: back(9001)}
	if err := m.SaveService(ctx, bad, &said); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a taken address: %v", err)
	}
	for len(m.State().Services) > 0 {
		if err := m.DeleteService(ctx, m.State().Services[0].ID, false, &said); err != nil {
			t.Fatal(err)
		}
	}
	for n := range 2 {
		if left := do(n, `ls /etc/virtomir-* /etc/systemd/system/virtomir-* 2>/dev/null; ss -Hltun 'sport = :7000'; ip -4 addr show | grep "$1/"; true`, shared); left != "" || len(m.State().Floats) != 0 {
			t.Errorf("left on %s: %s", names[n], left)
		}
	}
	do(2, `systemctl stop tcp1 udp2`)
}
