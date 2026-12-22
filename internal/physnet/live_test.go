package physnet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLiveFRR applies, replaces, refuses and removes a BGP section in this machine's FRR
// (zebra and bgpd must run): VIRTOMIR_LIVE_FRR=1 go test -run LiveFRR ./internal/physnet
func TestLiveFRR(t *testing.T) {
	if os.Getenv("VIRTOMIR_LIVE_FRR") == "" {
		t.Skip("VIRTOMIR_LIVE_FRR is not set; this changes the machine's BGP")
	}
	old := FRRFile
	FRRFile = filepath.Join(t.TempDir(), "virtomir-bgp.conf")
	defer func() { FRRFile = old }()
	r, ctx := Exec{}, t.Context()
	running := func() string {
		out, err := r.Run(ctx, "vtysh", "-c", "show running-config")
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	st := DetectFRR(ctx, r)
	if !st.BGPD {
		t.Fatalf("%+v", st)
	}
	t.Logf("FRR %s", st.Version)
	c := bgpConfig()
	c.Neighbors[0].Address, c.Neighbors[1].Address = "192.0.2.1", "2001:db8::2"
	c, err := ApplyBGP(ctx, r, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"router bgp 65011", "neighbor 192.0.2.1 remote-as 65000", "neighbor 192.0.2.1 description leaf1 eth49", "network 10.20.0.0/24", "network fd00:20::/64", "advertise-all-vni"} {
		if !strings.Contains(running(), want) {
			t.Errorf("FRR lacks %q:\n%s", want, running())
		}
	}
	ss, err := Sessions(ctx, r)
	if err != nil || len(ss) != 2 || ss[0].State == "Established" {
		t.Errorf("%+v %v", ss, err)
	}
	c.LocalAS = 65012
	if c, err = ApplyBGP(ctx, r, c); err != nil || c.AppliedAS != 65012 || strings.Contains(running(), "65011") {
		t.Errorf("another AS: %v\n%s", err, running())
	}
	bad := FRRFile + ".bad"
	if err := os.WriteFile(bad, []byte("router bgp 65013\n neighbor nonsense here\nexit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := r.Run(ctx, "vtysh", "--dryrun", "-f", bad); err == nil {
		t.Errorf("the dry run lets nonsense through: %s", out)
	}
	c.Enabled = false
	if _, err = ApplyBGP(ctx, r, c); err != nil || strings.Contains(running(), "router bgp") {
		t.Errorf("off: %v\n%s", err, running())
	}
}
