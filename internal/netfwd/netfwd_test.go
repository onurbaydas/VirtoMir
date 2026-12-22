package netfwd

import (
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	f := Forward{Network: "default", Protocol: "tcp", HostPort: " 08080", Machine: "m", From: []string{"192.168.1.7/24", "10.0.0.5"}}
	if err := f.Validate(); err != nil || f.Port != 8080 || f.HostPort != "8080" || f.From[0] != "192.168.1.0/24" || f.From[1] != "10.0.0.5/32" {
		t.Errorf("%+v %v", f, err)
	}
	for name, bad := range map[string]Forward{
		"port 0":          {Network: "n", Protocol: "tcp", HostPort: "0", Machine: "m"},
		"backwards":       {Network: "n", Protocol: "tcp", HostPort: "20-10", Machine: "m"},
		"too high":        {Network: "n", Protocol: "tcp", HostPort: "65000-70000", Machine: "m"},
		"moved range":     {Network: "n", Protocol: "tcp", HostPort: "10-20", Port: 30, Machine: "m"},
		"protocol":        {Network: "n", Protocol: "tcp; flush ruleset", HostPort: "1", Machine: "m"},
		"no target":       {Network: "n", Protocol: "tcp", HostPort: "1"},
		"two targets":     {Network: "n", Protocol: "tcp", HostPort: "1", Machine: "m", Address: "10.0.0.1"},
		"zone":            {Network: "n", Protocol: "tcp", HostPort: "1", Address: "fe80::1%eth0"},
		"quotes":          {Network: "n", Protocol: "tcp", HostPort: "1", Machine: "m", Comment: `x" drop`},
		"source network":  {Network: "n", Protocol: "tcp", HostPort: "1", Machine: "m", From: []string{"lan"}},
		"without network": {Protocol: "tcp", HostPort: "1", Machine: "m"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClash(t *testing.T) {
	have := []Forward{{ID: "a", Protocol: "tcp", HostPort: "100-200", HostAddress: "10.0.0.1"}}
	for _, c := range []struct {
		f    Forward
		want bool
	}{
		{Forward{ID: "b", Protocol: "tcp", HostPort: "200"}, true},
		{Forward{ID: "b", Protocol: "tcp", HostPort: "50-100", HostAddress: "10.0.0.1"}, true},
		{Forward{ID: "b", Protocol: "tcp", HostPort: "150", HostAddress: "10.0.0.2"}, false},
		{Forward{ID: "b", Protocol: "udp", HostPort: "150"}, false},
		{Forward{ID: "a", Protocol: "tcp", HostPort: "150"}, false}, // itself
	} {
		if _, got := Clash(have, c.f); got != c.want {
			t.Errorf("%+v: %v", c.f, got)
		}
	}
}

func resolved(t *testing.T) ([]Target, []View) {
	nets := []Net{{Name: "default", Bridge: "virbr0", Mode: "nat", Active: true, Subnets: []netip.Prefix{netip.MustParsePrefix("192.168.122.0/24"), netip.MustParsePrefix("fd00:1::/64")}},
		{Name: "off", Mode: "nat"}, {Name: "lan", Mode: "bridge", Active: true}}
	nics := []NIC{{Machine: "m1", Network: "default", Addresses: []netip.Addr{netip.MustParseAddr("172.17.0.1"), netip.MustParseAddr("fd00:1::7"), netip.MustParseAddr("192.168.122.7")}}, {Machine: "m2", Network: "default"}, {Machine: "m3", Network: "lan"}}
	fs := []Forward{
		{ID: "1", Network: "default", Protocol: "tcp", HostPort: "8080", Port: 80, Machine: "m1", From: []string{"10.0.0.0/8", "fd00::/8"}},
		{ID: "2", Network: "default", Protocol: "tcp", HostPort: "8081", Port: 80, Machine: "m1", HostAddress: "2001:db8::1"},
		{ID: "3", Network: "default", Protocol: "udp", HostPort: "3000-3010", Address: "192.168.122.50"},
		{ID: "4", Network: "default", Protocol: "tcp", HostPort: "1", Machine: "m2"},
		{ID: "5", Network: "off", Protocol: "tcp", HostPort: "2", Machine: "m1"},
		{ID: "6", Network: "lan", Protocol: "tcp", HostPort: "3", Machine: "m3"},
		{ID: "7", Network: "default", Protocol: "tcp", HostPort: "4", Address: "8.8.8.8"},
		{ID: "8", Network: "gone", Protocol: "tcp", HostPort: "5", Machine: "m1"},
		{ID: "9", Network: "default", Protocol: "tcp", HostPort: "6", Machine: "m3"},
	}
	return Resolve(fs, nets, nics)
}

func TestResolveAndRules(t *testing.T) {
	ts, vs := resolved(t)
	if len(ts) != 3 || vs[0].To != "192.168.122.7" || vs[1].To != "fd00:1::7" || vs[2].To != "192.168.122.50" {
		t.Fatalf("%+v", vs)
	}
	for _, v := range vs[3:] {
		if v.Problem == "" || v.To != "" {
			t.Errorf("%s: %+v", v.ID, v)
		}
	}
	rules := Ruleset(ts)
	for _, want := range []string{
		`meta nfproto ipv4 fib daddr type local ip saddr { 10.0.0.0/8 } tcp dport 8080 dnat ip to 192.168.122.7:80 comment "virtomir 1"`,
		`meta nfproto ipv6 ip6 daddr 2001:db8::1 tcp dport 8081 dnat ip6 to [fd00:1::7]:80 comment "virtomir 2"`,
		`udp dport 3000-3010 dnat ip to 192.168.122.50 comment "virtomir 3"`,
	} {
		if strings.Count(rules, want) != 2 {
			t.Errorf("lacks %s:\n%s", want, rules)
		}
	}
	if strings.Count(rules, "masquerade") != 1 {
		t.Error("one masquerade rule per bridge")
	}
	if s := Ruleset(nil); strings.Contains(s, "chain") || !strings.Contains(s, "delete table") {
		t.Errorf("nothing to forward: %s", s)
	}
}

// The rules as nft itself reads them; it needs root.
func TestNftTakesTheRules(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil || os.Geteuid() != 0 {
		t.Skip("no nft, or not root")
	}
	if out, err := exec.Command("nft", "list", "tables").CombinedOutput(); err != nil {
		t.Skipf("nft does not work here: %s", out)
	}
	ts, _ := resolved(t)
	cmd := exec.Command("nft", "-c", "-f", "-")
	cmd.Stdin = strings.NewReader(Ruleset(ts))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s\n%s", out, Ruleset(ts))
	}
}
