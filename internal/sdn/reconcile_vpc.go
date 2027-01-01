package sdn

import (
	"context"
	"net/netip"
	"slices"
	"strings"
)

// ReconcileVPC makes the VPC's logical router exist.
func ReconcileVPC(ctx context.Context, nb NB, vpc VPC) error {
	lr := routerName(vpc.ID)
	if _, err := nb.Run(ctx, "--may-exist", "lr-add", lr); err != nil {
		return err
	}
	_, err := nb.Run(ctx, "set", "Logical_Router", lr, "external_ids:virtomir-project="+vpc.ProjectID, "external_ids:virtomir-vpc="+vpc.ID)
	return err
}

// DeleteVPCResources removes the VPC's logical router.
func DeleteVPCResources(ctx context.Context, nb NB, vpcID string) error {
	_, err := nb.Run(ctx, "--if-exists", "lr-del", routerName(vpcID))
	return err
}

// guestMTU is what machines are told to send at most: between hosts their packets travel inside
// Geneve (58 bytes) and, when that is on, IPsec, over networks of 1500. Larger ones would be cut
// in two on the way, and lost where a firewall drops fragments.
const guestMTU = "1390"

// dhcpOptions is the OVN DHCP options of a subnet (server_id and router are the gateway).
func dhcpOptions(sub Subnet) []string {
	opts := []string{
		"options:server_id=" + sub.GatewayIP,
		"options:server_mac=" + routerMAC(sub.ID),
		"options:router=" + sub.GatewayIP,
		"options:lease_time=3600",
		"options:mtu=" + guestMTU,
	}
	if dns := dnsOf(sub.DNSServers, false); len(dns) > 0 {
		opts = append(opts, "options:dns_server={"+strings.Join(dns, ",")+"}")
	}
	return opts
}

// ReconcileSubnet makes the subnet's logical switch, its DHCP options and its link to the
// VPC router exist, and returns the DHCP options' UUID ("" without DHCP).
func ReconcileSubnet(ctx context.Context, nb NB, vpc VPC, sub Subnet) (string, error) {
	p, err := netip.ParsePrefix(sub.CIDR)
	if err != nil {
		return "", err
	}
	ls, lrp, lsp := switchName(sub.ID), routerPort(sub.ID), switchRouter(sub.ID)
	steps := [][]string{
		{"--may-exist", "ls-add", ls},
		{"set", "Logical_Switch", ls, "other_config:subnet=" + sub.CIDR, "external_ids:virtomir-subnet=" + sub.ID, "external_ids:virtomir-vpc=" + vpc.ID},
		nil, // the router's port: routerPortSteps
		{"--may-exist", "lsp-add", ls, lsp},
		{"lsp-set-type", lsp, "router"},
		{"lsp-set-addresses", lsp, "router"},
		{"lsp-set-options", lsp, "router-port=" + lrp},
	}
	for _, s := range steps {
		if s == nil {
			if err := routerPortSteps(ctx, nb, routerName(vpc.ID), sub, p.Bits()); err != nil {
				return "", err
			}
			continue
		}
		if _, err := nb.Run(ctx, s...); err != nil {
			return "", err
		}
	}
	if !sub.DHCPEnabled {
		return "", nil
	}
	// One DHCP_Options row per subnet, found again by its external ID.
	out, err := nb.Run(ctx, "--bare", "--columns=_uuid", "find", "DHCP_Options", "external_ids:virtomir-subnet="+sub.ID)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if i := strings.IndexByte(id, '\n'); i >= 0 {
		id = id[:i]
	}
	if id == "" {
		args := append([]string{"create", "DHCP_Options", "cidr=" + sub.CIDR, "external_ids:virtomir-subnet=" + sub.ID}, dhcpOptions(sub)...)
		out, err := nb.Run(ctx, args...)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(out)), nil
	}
	args := append([]string{"set", "DHCP_Options", id, "cidr=" + sub.CIDR}, dhcpOptions(sub)...)
	_, err = nb.Run(ctx, args...)
	return id, err
}

// DeleteSubnetResources removes the subnet's switch, its router port and its DHCP options.
func DeleteSubnetResources(ctx context.Context, nb NB, vpcID string, sub Subnet) error {
	steps := [][]string{
		{"--if-exists", "lsp-del", switchRouter(sub.ID)},
		{"--if-exists", "lrp-del", routerPort(sub.ID)},
		{"--if-exists", "ls-del", switchName(sub.ID)},
	}
	if sub.OVNDHCPID != "" {
		steps = append(steps, []string{"--if-exists", "destroy", "DHCP_Options", sub.OVNDHCPID})
	}
	if sub.OVNDHCP6ID != "" {
		steps = append(steps, []string{"--if-exists", "destroy", "DHCP_Options", sub.OVNDHCP6ID})
	}
	for _, s := range steps {
		if _, err := nb.Run(ctx, s...); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileSubnet6 adds the subnet's IPv6 after ReconcileSubnet and returns the UUID of its
// DHCPv6 options ("" when it has none).
func ReconcileSubnet6(ctx context.Context, nb NB, sub Subnet) (string, error) {
	return reconcileSubnet6(ctx, nb, sub)
}

// ReconcileRoutes sets a router's static routes (the default route belongs to the gateway).
func ReconcileRoutes(ctx context.Context, nb NB, r Router) error {
	lr := routerName(r.VPCID)
	for _, rt := range r.Routes {
		if _, err := nb.Run(ctx, "--may-exist", "lr-route-add", lr, rt.DestinationCIDR, rt.NextHopIP); err != nil {
			return err
		}
	}
	return nil
}

// ReplaceRoutes moves a router from the static routes of old to those of next: routes
// that are gone are deleted, the others added (ReconcileRoutes only adds).
func ReplaceRoutes(ctx context.Context, nb NB, old, next Router) error {
	lr := routerName(next.VPCID)
	for _, rt := range old.Routes {
		if !slices.Contains(next.Routes, rt) {
			if _, err := nb.Run(ctx, "--if-exists", "lr-route-del", lr, rt.DestinationCIDR, rt.NextHopIP); err != nil {
				return err
			}
		}
	}
	return ReconcileRoutes(ctx, nb, next)
}

// RemoveSubnetSNAT stops SNAT for a subnet that left a VPC with an external gateway.
func RemoveSubnetSNAT(ctx context.Context, nb NB, vpcID, cidr string) error {
	_, err := nb.Run(ctx, "--if-exists", "lr-nat-del", routerName(vpcID), "snat", cidr)
	return err
}
