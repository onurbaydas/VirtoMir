package snmp

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func host() Host {
	return Host{Name: "hv-01", Version: "1.0", Libvirt: true, CPUPercent: 12.5, MemTotalMiB: 65536, HA: true, Quorum: true,
		Machines: []Machine{{UUID: "u1", Name: "web", State: "running", VCPUs: 2, CPUPercent: 50}, {UUID: "u2", Name: "db", State: "shutoff"}},
		Pools:    []Pool{{Name: "default", Type: "dir", Active: true, SizeMiB: 5e12, FreeMiB: 10, UsedPercent: 90}},
		Members:  []Member{{ID: "a", Name: "hv-01", Reachable: true}, {ID: "b", Name: "hv-02"}}}
}

func TestVars(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range host().Vars() {
		o := dotted(v.OID)
		if seen[o] || !v.OID.under(Root) {
			t.Fatalf("object %s twice or outside the MIB", o)
		}
		seen[o] = true
	}
	// The same thing keeps its row number whatever else there is.
	a, b := indexer{}, indexer{}
	a.of("other")
	if a.of("u1") != b.of("u1") {
		t.Fatal("the row number depends on the other rows")
	}
	if ToGauge(5e12) != 1<<32-1 || ToGauge(-1) != 0 {
		t.Fatal("a gauge wraps")
	}
}

// Every object the agent serves is in the MIB file, and the other way round.
func TestMIBFile(t *testing.T) {
	raw, err := os.ReadFile("../../contrib/snmp/VIRTOMIR-MIB.txt")
	if err != nil {
		t.Fatal(err)
	}
	count := func(parent string) int {
		return len(regexp.MustCompile(`(?m)^    ::= \{ `+parent+` \d+ \}$`).FindAllString(string(raw), -1))
	}
	cells := map[string]map[uint32]bool{}
	for _, v := range host().Vars() {
		for name, p := range map[string]OID{"virtomirHost": hostObjects, "virtomirMachineEntry": machineEntry, "virtomirPoolEntry": poolEntry, "virtomirMemberEntry": memberEntry} {
			if v.OID.under(p) {
				if cells[name] == nil {
					cells[name] = map[uint32]bool{}
				}
				cells[name][v.OID[len(p)]] = true
			}
		}
	}
	for name, c := range cells {
		want := count(name)
		if name != "virtomirHost" {
			want-- // the index
		}
		if len(c) != want {
			t.Errorf("%s: the agent has %d objects, the MIB %d", name, len(c), want)
		}
	}
}

// The agent against the host's real snmpd, when there is one.
func TestSnmpd(t *testing.T) {
	bin, err := exec.LookPath("snmpd")
	if err != nil {
		t.Skip("no snmpd here")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "agentx")
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.LocalAddr().(*net.UDPAddr)
	_ = probe.Close()
	conf := filepath.Join(dir, "snmpd.conf")
	if err := os.WriteFile(conf, []byte("master agentx\nagentXSocket "+sock+"\nrocommunity secret 127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-f", "-Lf", filepath.Join(dir, "log"), "-C", "-c", conf, "-p", filepath.Join(dir, "pid"), "udp:"+addr.String())
	cmd.Env = append(os.Environ(), "SNMP_PERSISTENT_DIR="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	a := &Agent{Socket: sock, Root: Root, Descr: "test", Log: quiet, Walk: func() []Var { return host().Vars() }}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	for t0 := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		} else if time.Since(t0) > 10*time.Second {
			log, _ := os.ReadFile(filepath.Join(dir, "log"))
			t.Skipf("snmpd does not start here: %s", log)
		}
	}
	go a.Run(ctx)
	for t0 := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if ok, err := a.State(); ok {
			break
		} else if time.Since(t0) > 10*time.Second {
			t.Fatal("no session with snmpd: ", err)
		}
	}
	g := &gosnmp.GoSNMP{Target: "127.0.0.1", Port: uint16(addr.Port), Community: "secret", Version: gosnmp.Version2c, Timeout: 3 * time.Second, Retries: 2, MaxOids: 60}
	if err := g.Connect(); err != nil {
		t.Fatal(err)
	}
	defer g.Conn.Close()
	want := map[string]bool{}
	for _, v := range host().Vars() {
		want[dotted(v.OID)] = true
	}
	for name, walk := range map[string]func(string, gosnmp.WalkFunc) error{"getnext": g.Walk, "getbulk": g.BulkWalk} {
		got := map[string]any{}
		if err := walk(dotted(Root), func(p gosnmp.SnmpPDU) error { got[p.Name] = p.Value; return nil }); err != nil {
			t.Fatal(name, err)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d objects of %d", name, len(got), len(want))
		}
		if s, _ := got[dotted(hostObjects.with(1, 0))].([]byte); string(s) != "hv-01" {
			t.Fatalf("%s: name %v", name, got)
		}
	}
	res, err := g.Get([]string{dotted(hostObjects.with(4, 0)), dotted(hostObjects.with(99, 0))})
	if err != nil || gosnmp.ToBigInt(res.Variables[0].Value).Int64() != 1250 || res.Variables[1].Type != gosnmp.NoSuchInstance && res.Variables[1].Type != gosnmp.NoSuchObject {
		t.Fatalf("get: %+v %v", res, err)
	}
}

// Traps as Net-SNMP's own receiver reads them, when it is here.
func TestTraps(t *testing.T) {
	bin, err := exec.LookPath("snmptrapd")
	if err != nil {
		t.Skip("no snmptrapd here")
	}
	dir := t.TempDir()
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.LocalAddr().String()
	_ = probe.Close()
	conf, log := filepath.Join(dir, "conf"), filepath.Join(dir, "log")
	engine := "0x"
	for _, b := range []byte(EngineID()) {
		engine += string("0123456789abcdef"[b>>4]) + string("0123456789abcdef"[b&15])
	}
	if err := os.WriteFile(conf, []byte("authCommunity log public\ncreateUser -e "+engine+" mon SHA-256 passphrase1 AES passphrase1\nauthUser log mon priv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-f", "-On", "-Lf", log, "-C", "-c", conf, "udp:"+addr)
	cmd.Env = append(os.Environ(), "SNMP_PERSISTENT_DIR="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	logged := func(what string) {
		t.Helper()
		for t0 := time.Now(); ; time.Sleep(50 * time.Millisecond) {
			b, _ := os.ReadFile(log)
			if strings.Contains(string(b), what) {
				return
			}
			if time.Since(t0) > 10*time.Second {
				t.Fatalf("%q did not arrive: %s", what, b)
			}
		}
	}
	logged("NET-SNMP version")
	if err := Send(Receiver{Address: addr, Version: "v2c", Secret: "public"}, Alert{ID: "1", Severity: "critical", Subject: "db", Message: "two c"}); err != nil {
		t.Fatal(err)
	}
	logged("two c")
	logged(dotted(notifications.with(1)))
	if err := Send(Receiver{Address: addr, Version: "v3", User: "mon", Secret: "passphrase1"}, Alert{ID: "1", Severity: "critical", Subject: "db", Message: "three", Resolved: true}); err != nil {
		t.Fatal(err)
	}
	logged("three")
	logged(dotted(notifications.with(2)))
}

func TestReceiver(t *testing.T) {
	for _, r := range []Receiver{{}, {Address: "h", Version: "v2c"}, {Address: "h", Version: "v3", User: "u", Secret: "short"}, {Address: "h:x", Version: "v2c", Secret: "p"}, {Address: "h", Version: "v1", Secret: "p"}} {
		if r.Check() == nil {
			t.Errorf("%+v was accepted", r)
		}
	}
	for a, want := range map[string]string{"mon.lan": "mon.lan", "mon.lan:1162": "mon.lan", "2001:db8::1": "2001:db8::1"} {
		if h, _, err := (Receiver{Address: a}).split(); err != nil || h != want {
			t.Errorf("%s: %s %v", a, h, err)
		}
	}
	b1, s1 := clock(time.Unix(1<<20-1+1700000000, 0))
	b2, s2 := clock(time.Unix(1<<20+1700000000, 0))
	if b1 != 0 || b2 != 1 || s2 != 0 || s1 != 1<<20-1 {
		t.Fatal("the engine's clock goes back")
	}
}
