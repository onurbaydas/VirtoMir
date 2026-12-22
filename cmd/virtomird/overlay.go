package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"time"

	"github.com/onurbaydas/virtomir/internal/overlay"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// keepTunnels gives the active VXLAN networks their tunnel devices (ADR-0054), after
// network changes and reboots alike, by checking every few seconds.
func keepTunnels(ctx context.Context, c *virt.Client, sec *overlay.Secure, log *slog.Logger) {
	if runtime.GOOS != "linux" {
		return
	}
	r := overlay.New(overlay.Exec{}, log)
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	last := ""
	// Most hosts have no VXLAN network: after one clean-up of stale devices, an empty set
	// costs nothing more until a network appears.
	idle := false
	for {
		var msg string
		if nets, err := c.VXLANTunnels(); err == nil && !(idle && len(nets) == 0) {
			idle = len(nets) == 0
			want := make([]overlay.Tunnel, 0, len(nets))
			for _, n := range nets {
				w := overlay.Tunnel{VNI: n.VNI, Bridge: n.Bridge, Peers: n.Peers}
				if n.Encrypted {
					if sec == nil {
						msg = "no key for encrypted networks"
						continue
					}
					if err := sec.Ensure(ctx); err != nil {
						msg = err.Error()
						continue // never in the clear
					}
					var missing []netip.Addr
					w.Local = sec.Local()
					if w.Peers, missing = sec.Inner(n.Peers); len(missing) > 0 {
						msg = fmt.Sprintf("encrypted network %s: no key yet for %v", n.Bridge, missing)
					}
				}
				want = append(want, w)
			}
			if err := r.Reconcile(ctx, want); err != nil {
				msg = err.Error()
			}
		}
		if msg != "" && msg != last {
			log.Warn("vxlan tunnels", "err", msg)
		}
		last = msg
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
