package sdn

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// realOVN starts databases and ovn-northd of its own, without a switch or a tunnel; it is
// skipped where OVN is not installed.
func realOVN(t *testing.T) (NB, func(datapath, microflow string) string) {
	t.Helper()
	for _, n := range []string{"ovsdb-server", "ovsdb-tool", "ovn-northd", "ovn-nbctl", "ovn-trace"} {
		if _, err := exec.LookPath(n); err != nil {
			t.Skip("no " + n)
		}
	}
	dir := t.TempDir()
	run := func(name string, args ...string) string {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %s", name, args, out)
		}
		return string(out)
	}
	args := []string{"--remote=punix:" + dir + "/db.sock", "--unixctl=" + dir + "/ctl", "--no-chdir"}
	for _, d := range []string{"nb", "sb"} {
		schema := "/usr/share/ovn/ovn-" + d + ".ovsschema"
		if _, err := os.Stat(schema); err != nil {
			t.Skip("no OVN schema")
		}
		run("ovsdb-tool", "create", filepath.Join(dir, d+".db"), schema)
		args = append(args, filepath.Join(dir, d+".db"))
	}
	db := "unix:" + dir + "/db.sock"
	for _, c := range [][]string{append([]string{"ovsdb-server"}, args...), {"ovn-northd", "--ovnnb-db=" + db, "--ovnsb-db=" + db, "--unixctl=" + dir + "/northd", "--no-chdir"}} {
		cmd := exec.Command(c[0], c[1:]...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		time.Sleep(300 * time.Millisecond)
	}
	nb := NB{R: Exec{}, DB: db}
	if _, err := nb.Run(t.Context(), "init"); err != nil {
		t.Fatal(err)
	}
	return nb, func(dp, flow string) string {
		run("ovn-nbctl", "--db="+db, "--wait=sb", "sync")
		return run("ovn-trace", "--db="+db, "--ct=new", "--minimal", dp, flow)
	}
}

func TestRealOVN(t *testing.T) {
	nb, trace := realOVN(t)
	ctx := context.Background()
	vpc := VPC{ID: "prod", ProjectID: "web", IPv4CIDR: "10.0.0.0/16", IPv6CIDR: "fd12::/48"}
	sub := Subnet{ID: "sub-a", VPCID: "prod", CIDR: "10.0.1.0/24", GatewayIP: "10.0.1.1", IPv6CIDR: "fd12:0:0:1::/64", GatewayIPv6: "fd12:0:0:1::1", DHCPEnabled: true, DNSServers: []string{"9.9.9.9", "2620:fe::fe"}}
	var ports []Port
	for range 2 { // twice: everything can be repeated
		if err := ReconcileVPC(ctx, nb, vpc); err != nil {
			t.Fatal(err)
		}
		var err error
		if sub.OVNDHCPID, err = ReconcileSubnet(ctx, nb, vpc, sub); err != nil {
			t.Fatal(err)
		}
		if sub.OVNDHCP6ID, err = ReconcileSubnet6(ctx, nb, sub); err != nil || sub.OVNDHCP6ID == "" {
			t.Fatal(sub.OVNDHCP6ID, err)
		}
		ports = nil
		for i := 1; i <= 2; i++ {
			p := Port{ID: fmt.Sprintf("vm-port-%d", i), SubnetID: sub.ID, VMUUID: "u", MAC: fmt.Sprintf("52:54:00:00:00:0%d", i), IP: fmt.Sprintf("10.0.1.1%d", i)}
			if err := ReconcilePort(ctx, nb, p, sub); err != nil {
				t.Fatal(err)
			}
			p.IPv6 = eui64(sub.IPv6CIDR, p.MAC)
			ports = append(ports, p)
		}
		sg := SecurityGroup{ID: "aaaaaaaaaaaaaaaa", ProjectID: "web", DefaultDeny: true, MemberPorts: []string{ports[1].ID}, Rules: []SecurityRule{
			{Direction: "ingress", Action: "allow-related", Priority: 1000, Protocol: "tcp", PortMin: 443, PortMax: 443},
			{Direction: "ingress", Action: "allow-related", Priority: 1000, Protocol: "tcp", PortMin: 5432, PortMax: 5432, RemoteGroupID: "aaaaaaaaaaaaaaaa"},
			{Direction: "ingress", Action: "allow-related", Priority: 1000, Protocol: "icmp", RemoteCIDR: "0.0.0.0/0"},
		}}
		if err := ReconcileSecurityGroup(ctx, nb, sg); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, l3 string
		port     int
		want     bool
	}{
		{"IPv4 443", fmt.Sprintf("ip4.src==%s && ip4.dst==%s && ip.ttl==64", ports[0].IP, ports[1].IP), 443, true},
		{"IPv4 22", fmt.Sprintf("ip4.src==%s && ip4.dst==%s && ip.ttl==64", ports[0].IP, ports[1].IP), 22, false},
		{"IPv4 5432 from outside the group", fmt.Sprintf("ip4.src==%s && ip4.dst==%s && ip.ttl==64", ports[0].IP, ports[1].IP), 5432, false},
		{"IPv6 443", fmt.Sprintf("ip6.src==%s && ip6.dst==%s && ip.ttl==64", ports[0].IPv6, ports[1].IPv6), 443, true},
		{"IPv6 22", fmt.Sprintf("ip6.src==%s && ip6.dst==%s && ip.ttl==64", ports[0].IPv6, ports[1].IPv6), 22, false},
		{"IPv6 neighbour search", fmt.Sprintf("ip6.src==%s && ip6.dst==%s && ip.ttl==255 && nd.target==%s && nd_ns", ports[0].IPv6, ports[1].IPv6, ports[1].IPv6), 0, true},
		{"a forged IPv6 source", fmt.Sprintf("ip6.src==fd12:0:0:1::bad && ip6.dst==%s && ip.ttl==64", ports[1].IPv6), 443, false},
	} {
		if c.port != 0 {
			c.l3 += fmt.Sprintf(" && tcp.dst==%d", c.port)
		}
		out := trace(switchName(sub.ID), fmt.Sprintf(`inport=="%s" && eth.src==%s && eth.dst==%s && %s`, ports[0].ID, ports[0].MAC, ports[1].MAC, c.l3))
		if got := strings.Contains(out, fmt.Sprintf("output(%q)", ports[1].ID)) || c.port == 0 && strings.Contains(out, "nd_na"); got != c.want {
			t.Errorf("%s: let through: %v\n%s", c.name, got, out)
		}
	}

	lb := LoadBalancer{ID: "lb1", ProjectID: "web", VIP: "10.0.1.200", Port: 80, Protocol: "tcp", Members: []string{ports[0].IP + ":8080", ports[1].IP + ":8080"},
		AttachedSwitches: []string{switchName(sub.ID)}, AttachedRouters: []string{routerName(vpc.ID)}, HealthCheck: &HealthCheckSpec{IntervalSeconds: 5, TimeoutSeconds: 3, Rise: 2, Fall: 3}}
	member := func(ip string) (string, Subnet, bool) {
		for _, p := range ports {
			if p.IP == ip {
				return p.ID, sub, true
			}
		}
		return "", sub, false
	}
	gw := ExternalGateway{VPCID: vpc.ID, ExternalNetwork: "physnet1", ExternalIP: "203.0.113.2/24", GatewayIP: "203.0.113.1", GatewayChassis: "host1"}
	fip := FloatingIP{ID: "f", VPCID: vpc.ID, ExternalIP: "203.0.113.9", InternalIP: ports[0].IP, PortID: ports[0].ID}
	for range 2 {
		if err := ReconcileLoadBalancer(ctx, nb, lb, member); err != nil {
			t.Fatal(err)
		}
		if err := ReconcileExternalGateway(ctx, nb, gw, []Subnet{sub}); err != nil {
			t.Fatal(err)
		}
		if err := ReconcileFloatingIP(ctx, nb, fip, ports[0].MAC); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReplaceRoutes(ctx, nb, Router{VPCID: vpc.ID}, Router{VPCID: vpc.ID, Routes: []Route{{DestinationCIDR: "172.16.0.0/12", NextHopIP: "10.0.1.11"}}}); err != nil {
		t.Fatal(err)
	}

	// And all of it away again.
	if err := RemoveExternalGateway(ctx, nb, vpc.ID); err != nil {
		t.Fatal(err)
	}
	if err := DeleteLoadBalancerResources(ctx, nb, lb); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSecurityGroupResources(ctx, nb, "aaaaaaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSubnetResources(ctx, nb, vpc.ID, sub); err != nil {
		t.Fatal(err)
	}
	if err := DeleteVPCResources(ctx, nb, vpc.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"Logical_Switch", "Logical_Router", "Load_Balancer", "Port_Group", "DHCP_Options", "NAT", "ACL"} {
		if out, err := nb.Run(ctx, "--bare", "--columns=_uuid", "list", table); err != nil || strings.TrimSpace(string(out)) != "" {
			t.Errorf("%s is left: %s %v", table, out, err)
		}
	}
}

func TestSubnet6(t *testing.T) {
	st := &state{Subnets: map[string]Subnet{"a": {ID: "a", VPCID: "v", Name: "A", IPv6CIDR: "fd12::/64"}}}
	vpc := VPC{ID: "v", IPv6CIDR: "fd12::/63"}
	got, err := validateSubnet6(st, vpc, Subnet{ID: "b", VPCID: "v", IPv6CIDR: Auto})
	if err != nil || got.IPv6CIDR != "fd12:0:0:1::/64" || got.GatewayIPv6 != "fd12:0:0:1::1" {
		t.Fatalf("%+v %v", got, err)
	}
	st.Subnets["b"] = got
	for name, c := range map[string]string{"full": Auto, "taken": "fd12::/64", "outside": "fd13::/64", "not a /64": "fd12::/80", "IPv4": "10.0.0.0/24"} {
		if _, err := validateSubnet6(st, vpc, Subnet{ID: "c", VPCID: "v", IPv6CIDR: c}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := validateSubnet6(st, VPC{ID: "v"}, Subnet{ID: "c", VPCID: "v", IPv6CIDR: Auto}); err == nil {
		t.Error("a VPC without IPv6")
	}
	if a := eui64("fd12:0:0:1::/64", "52:54:00:12:34:56"); a != "fd12::1:5054:ff:fe12:3456" {
		t.Error(a)
	}
	v := VPC{IPv6CIDR: Auto}
	if err := v.validate6(); err != nil || !strings.HasPrefix(v.IPv6CIDR, "fd") || !strings.HasSuffix(v.IPv6CIDR, "/48") {
		t.Error(v.IPv6CIDR, err)
	}
}
