package power

import (
	"bytes"
	"errors"
	"fmt"
	"net"
)

// Packet is the magic packet a network card starts its host for.
func Packet(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return nil, fmt.Errorf("%q is not the address of a network card", mac)
	}
	return append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(hw, 16)...), nil
}

// Broadcast is the address every host of a network hears.
func Broadcast(n *net.IPNet) net.IP {
	ip := n.IP.To4()
	if ip == nil || len(n.Mask) != 4 {
		return nil
	}
	if ones, _ := n.Mask.Size(); ones > 30 {
		return nil
	}
	out := make(net.IP, 4)
	for i := range out {
		out[i] = ip[i] | ^n.Mask[i]
	}
	return out
}

// Send sends the packets into every network this host has an IPv4 address in.
func Send(cards []Card) error {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	var to []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() {
			if b := Broadcast(n); b != nil {
				to = append(to, b)
			}
		}
	}
	return sendTo(cards, to, 9)
}

func sendTo(cards []Card, to []net.IP, port int) error {
	if len(cards) == 0 {
		return errors.New("no network card of it is known that could switch it on")
	}
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return err
	}
	defer c.Close()
	sent := 0
	var last error
	for _, card := range cards {
		p, err := Packet(card.MAC)
		if err != nil {
			last = err
			continue
		}
		for _, ip := range to {
			if _, err := c.WriteToUDP(p, &net.UDPAddr{IP: ip, Port: port}); err != nil {
				last = err
				continue
			}
			sent++
		}
	}
	if sent == 0 {
		return fmt.Errorf("no wake-up packet could be sent: %w", errors.Join(last, errors.New("no network to send it into")))
	}
	return nil
}
