package physnet

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
)

// Taken finds addresses somebody on the wire answers for: the host's ARP and NDP tables.
// The value is the hardware address that holds it.
func Taken(ctx context.Context, r Runner) map[netip.Addr]string {
	out := map[netip.Addr]string{}
	raw, err := r.Run(ctx, "ip", "-j", "neigh", "show")
	if err != nil {
		return out
	}
	var list []struct {
		Dst    string   `json:"dst"`
		Dev    string   `json:"dev"`
		LLAddr string   `json:"lladdr"`
		State  []string `json:"state"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return out
	}
	for _, n := range list {
		a, err := netip.ParseAddr(n.Dst)
		if err != nil || n.LLAddr == "" || slices.Contains(n.State, "FAILED") || slices.Contains(n.State, "INCOMPLETE") {
			continue
		}
		out[a.Unmap()] = strings.ToLower(n.LLAddr)
	}
	return out
}

// Answers asks an address directly: one that nobody has talked to lately is in no table.
func Answers(ctx context.Context, r Runner, a netip.Addr) bool {
	_, err := r.Run(ctx, "ping", "-c", "1", "-W", "1", "-n", a.String())
	return err == nil
}
