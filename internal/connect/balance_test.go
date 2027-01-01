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
	if in := f[a].in[0]; !strings.Contains(in, "server s1 10.0.0.9:5432") || !strings.Contains(in, "\n@@\n") {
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
	st := must(m.ServicesUp(ctx, a))[s.ID]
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
	if st := must(m.ServicesUp(ctx, a)); st[m.State().Services[1].ID].Refused == 0 {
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
