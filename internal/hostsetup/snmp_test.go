package hostsetup

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestConfigureSNMP(t *testing.T) {
	s, f := newSetup(t)
	write(t, s, "/etc/snmp/snmpd.conf", "rocommunity mine 127.0.0.1\n")
	read := func(p string) string { b, _ := os.ReadFile(s.path(p)); return string(b) }
	a := SNMPAccess{Community: "mon", From: "10.0.0.7/24", Listen: "10.0.0.1"}
	for range 2 { // the second time adds nothing
		if err := s.ConfigureSNMP(t.Context(), a, ".1.3.6.1.4.1.99999"); err != nil {
			t.Fatal(err)
		}
	}
	if c := read("/etc/snmp/snmpd.conf"); !strings.HasPrefix(c, "rocommunity mine 127.0.0.1\n") || strings.Count(c, snmpDropIn) != 1 {
		t.Error(c)
	}
	good := read(snmpDropIn)
	for _, want := range []string{"master agentx\n", "rocommunity mon 10.0.0.0/24 -V virtomir\n", "agentaddress udp:10.0.0.1:161\n"} {
		if !strings.Contains(good, want) {
			t.Errorf("lacks %q:\n%s", want, good)
		}
	}
	if st, _ := os.Stat(s.path(snmpDropIn)); st.Mode().Perm() != 0o600 {
		t.Errorf("the community can be read by all: %v", st.Mode())
	}
	for _, bad := range []SNMPAccess{{Community: "mon"}, {Community: "mon", From: "0.0.0.0/0"}, {Community: "a b", From: "10.0.0.0/8"}, {Community: "x\nexec y", From: "10.0.0.0/8"}, {Community: "mon", From: "10.0.0.0/8", Listen: "eth0"}} {
		if err := s.ConfigureSNMP(t.Context(), bad, ".1"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// One snmpd does not start with is taken back.
	f.fail["systemctl is-active"] = errors.New("failed")
	a.Listen = "10.0.0.99"
	if err := s.ConfigureSNMP(t.Context(), a, ".1.3.6.1.4.1.99999"); err == nil || !strings.Contains(err.Error(), "taken back") {
		t.Error(err)
	}
	if read(snmpDropIn) != good {
		t.Errorf("the old settings are gone:\n%s", read(snmpDropIn))
	}
}
