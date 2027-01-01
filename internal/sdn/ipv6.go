package sdn

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// IPv6 next to IPv4 (#45): a VPC may have an IPv6 prefix and each subnet a /64 of it.
// Machines get their address from the MAC (EUI-64), as OVN's own IPAM gives it, by DHCPv6
// when the subnet has DHCP and from router advertisements otherwise.

// Auto as ipv6Cidr lets VirtoMir choose the prefix.
const Auto = "auto"

func parsePrefix6(s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(s)
	return p, err == nil && p.Addr().Is6() && !p.Addr().Is4In6() && p.Masked() == p
}

// uniqueLocal is a random private /48 (RFC 4193).
func uniqueLocal() string {
	a := [16]byte{0: 0xfd}
	_, _ = rand.Read(a[1:6])
	return netip.PrefixFrom(netip.AddrFrom16(a), 48).String()
}

func (v *VPC) validate6() error {
	if v.IPv6CIDR == Auto {
		v.IPv6CIDR = uniqueLocal()
	}
	if v.IPv6CIDR == "" {
		return nil
	}
	p, ok := parsePrefix6(v.IPv6CIDR)
	if !ok || p.Bits() > 64 || p.Bits() < 32 {
		return invalidf("%q is not an IPv6 network like fd12:3456:789a::/48 (/32 to /64)", v.IPv6CIDR)
	}
	v.IPv6CIDR = p.String()
	return nil
}

// next64 is the /64 after p.
func next64(p netip.Prefix) netip.Prefix {
	a := p.Addr().As16()
	for i := 7; i >= 0; i-- {
		a[i]++
		if a[i] != 0 {
			break
		}
	}
	return netip.PrefixFrom(netip.AddrFrom16(a), 64)
}

func validateSubnet6(st *state, vpc VPC, sub Subnet) (Subnet, error) {
	if sub.IPv6CIDR == "" {
		sub.GatewayIPv6 = ""
		return sub, nil
	}
	if vpc.IPv6CIDR == "" {
		return sub, invalidf("the VPC has no IPv6 network; give it one first")
	}
	outer := netip.MustParsePrefix(vpc.IPv6CIDR)
	taken := map[netip.Prefix]string{}
	for _, o := range st.Subnets {
		if o.VPCID == sub.VPCID && o.ID != sub.ID && o.IPv6CIDR != "" {
			taken[netip.MustParsePrefix(o.IPv6CIDR)] = o.Name
		}
	}
	var p netip.Prefix
	if sub.IPv6CIDR == Auto {
		for p = netip.PrefixFrom(outer.Addr(), 64); ; p = next64(p) {
			if _, used := taken[p]; !used {
				break
			}
		}
		if !outer.Contains(p.Addr()) {
			return sub, invalidf("%s has no free /64 left", vpc.IPv6CIDR)
		}
	} else {
		var ok bool
		if p, ok = parsePrefix6(sub.IPv6CIDR); !ok || p.Bits() != 64 {
			return sub, invalidf("%q is not an IPv6 /64 like fd12:3456:789a:1::/64", sub.IPv6CIDR)
		}
		if !containsPrefix(outer, p) {
			return sub, invalidf("%s is not inside the VPC's %s", sub.IPv6CIDR, vpc.IPv6CIDR)
		}
		if name, used := taken[p]; used {
			return sub, invalidf("subnet %s uses %s already", name, sub.IPv6CIDR)
		}
	}
	sub.IPv6CIDR, sub.GatewayIPv6 = p.String(), p.Addr().Next().String()
	return sub, nil
}

// eui64 is the address a machine with mac gets in the /64.
func eui64(cidr, mac string) string {
	p, ok := parsePrefix6(cidr)
	hw, err := net.ParseMAC(mac)
	if !ok || err != nil || len(hw) != 6 {
		return ""
	}
	a := p.Addr().As16()
	copy(a[8:], []byte{hw[0] ^ 2, hw[1], hw[2], 0xff, 0xfe, hw[3], hw[4], hw[5]})
	return netip.AddrFrom16(a).String()
}

// addresses is a port's "MAC IPv4 [IPv6]" as OVN wants it.
func (p Port) addresses() string {
	return strings.TrimSpace(p.MAC + " " + p.IP + " " + p.IPv6)
}

func dnsOf(servers []string, v6 bool) []string {
	var out []string
	for _, s := range servers {
		if a, err := netip.ParseAddr(s); err == nil && a.Is6() == v6 {
			out = append(out, s)
		}
	}
	return out
}

func rowID(out []byte) string {
	id, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(id)
}

// reconcileSubnet6 gives the switch its prefix and the router its address and
// advertisements, and returns the DHCPv6 options' UUID ("" without DHCP).
func reconcileSubnet6(ctx context.Context, nb NB, sub Subnet) (string, error) {
	p, ok := parsePrefix6(sub.IPv6CIDR)
	if !ok {
		return "", nil
	}
	lrp, mode := routerPort(sub.ID), "slaac"
	if sub.DHCPEnabled {
		mode = "dhcpv6_stateful"
	}
	for _, s := range [][]string{
		{"set", "Logical_Switch", switchName(sub.ID), "other_config:ipv6_prefix=" + p.Addr().String()},
		{"set", "Logical_Router_Port", lrp, "ipv6_ra_configs:address_mode=" + mode, "ipv6_ra_configs:send_periodic=true", "ipv6_ra_configs:mtu=" + guestMTU},
	} {
		if _, err := nb.Run(ctx, s...); err != nil {
			return "", err
		}
	}
	if !sub.DHCPEnabled {
		return "", nil
	}
	opts := []string{"cidr=\"" + sub.IPv6CIDR + "\"", "options:server_id=" + routerMAC(sub.ID)}
	if dns := dnsOf(sub.DNSServers, true); len(dns) > 0 {
		opts = append(opts, "options:dns_server={"+strings.Join(dns, ",")+"}")
	}
	out, err := nb.Run(ctx, "--bare", "--columns=_uuid", "find", "DHCP_Options", "external_ids:virtomir-subnet6="+sub.ID)
	if err != nil {
		return "", err
	}
	if id := rowID(out); id != "" {
		_, err = nb.Run(ctx, append([]string{"set", "DHCP_Options", id}, opts...)...)
		return id, err
	}
	out, err = nb.Run(ctx, append([]string{"create", "DHCP_Options", "external_ids:virtomir-subnet6=" + sub.ID}, opts...)...)
	return rowID(out), err
}

// routerPortSteps makes the subnet's port on the VPC router. A port that got its IPv6 later
// has other networks than lrp-add would check for, so those are set afterwards.
func routerPortSteps(ctx context.Context, nb NB, lr string, sub Subnet, bits int) error {
	lrp, v4 := routerPort(sub.ID), fmt.Sprintf("%s/%d", sub.GatewayIP, bits)
	if sub.IPv6CIDR == "" {
		_, err := nb.Run(ctx, "--may-exist", "lrp-add", lr, lrp, routerMAC(sub.ID), v4)
		return err
	}
	v6 := sub.GatewayIPv6 + "/64"
	out, err := nb.Run(ctx, "--bare", "--columns=_uuid", "find", "Logical_Router_Port", "name="+lrp)
	if err != nil {
		return err
	}
	if rowID(out) == "" {
		_, err = nb.Run(ctx, "lrp-add", lr, lrp, routerMAC(sub.ID), v4, v6)
		return err
	}
	_, err = nb.Run(ctx, "set", "Logical_Router_Port", lrp, fmt.Sprintf("networks=%q,%q", v4, v6))
	return err
}
