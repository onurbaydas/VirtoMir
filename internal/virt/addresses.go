package virt

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/digitalocean/go-libvirt"
)

// NICAddress is an adapter of a running machine and the addresses the host knows for it.
type NICAddress struct {
	MAC       string       `json:"mac"`
	Network   string       `json:"network,omitempty"`
	Bridge    string       `json:"bridge,omitempty"`
	Addresses []netip.Addr `json:"addresses"`
}

// MachineAddresses is a machine with its adapters.
type MachineAddresses struct {
	UUID string       `json:"uuid"`
	Name string       `json:"name"`
	NICs []NICAddress `json:"nics"`
}

// MachineAddresses lists every machine's adapters with their addresses: from DHCP leases,
// the guest agent where it answers, and the host's neighbour table.
func (c *Client) MachineAddresses(ctx context.Context) ([]MachineAddresses, error) {
	l, err := c.conn()
	if err != nil {
		return nil, err
	}
	out, err := c.addressesOn(ctx, l)
	if err != nil {
		return nil, err
	}
	if l, err := c.lxc(); err == nil { // containers live on a connection of their own
		if more, err := c.addressesOn(ctx, l); err == nil {
			out = append(out, more...)
		}
	}
	return out, nil
}

func (c *Client) addressesOn(ctx context.Context, l *libvirt.Libvirt) ([]MachineAddresses, error) {
	doms, _, err := l.ConnectListAllDomains(1, 0)
	if err != nil {
		return nil, classify(err)
	}
	nb := neighbors6(ctx)
	out := make([]MachineAddresses, 0, len(doms))
	for _, d := range doms {
		x, err := c.parseDomain(l, d, false)
		if err != nil {
			continue
		}
		m := MachineAddresses{UUID: formatUUID(d.UUID), Name: d.Name, NICs: []NICAddress{}}
		if x.Devices == nil {
			out = append(out, m)
			continue
		}
		known := map[string][]netip.Addr{}
		add := func(mac, s string) {
			s, _, _ = strings.Cut(s, "/")
			a, err := netip.ParseAddr(s)
			if err != nil || a.IsLoopback() || a.IsLinkLocalUnicast() || slices.Contains(known[mac], a) {
				return
			}
			known[mac] = append(known[mac], a)
		}
		if on, err := l.DomainIsActive(d); err == nil && on == 1 {
			sources := []libvirt.DomainInterfaceAddressesSource{libvirt.DomainInterfaceAddressesSrcLease, libvirt.DomainInterfaceAddressesSrcArp}
			if agentConnected(x) {
				sources = append(sources, libvirt.DomainInterfaceAddressesSrcAgent)
			}
			for _, src := range sources {
				ifs, err := l.DomainInterfaceAddresses(d, uint32(src), 0)
				if err != nil {
					continue
				}
				for _, ifc := range ifs {
					for _, a := range ifc.Addrs {
						if len(ifc.Hwaddr) > 0 {
							add(strings.ToLower(ifc.Hwaddr[0]), a.Addr)
						}
					}
				}
			}
		}
		for _, n := range x.Devices.Interfaces {
			if n.MAC == nil {
				continue
			}
			mac := strings.ToLower(n.MAC.Address)
			for _, a := range nb[mac] {
				add(mac, a)
			}
			nic := NICAddress{MAC: mac, Addresses: known[mac]}
			if nic.Addresses == nil {
				nic.Addresses = []netip.Addr{}
			}
			if n.Source != nil && n.Source.Network != nil {
				nic.Network = n.Source.Network.Network
			}
			if n.Source != nil && n.Source.Bridge != nil {
				nic.Bridge = n.Source.Bridge.Bridge
			}
			m.NICs = append(m.NICs, nic)
		}
		out = append(out, m)
	}
	return out, nil
}
