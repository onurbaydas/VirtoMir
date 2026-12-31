package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/api"
	"github.com/onurbaydas/virtomir/internal/ceph"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/insights"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/physnet"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// anomalyRecent: anomalies older than this no longer keep a vm.anomaly alert firing.
const anomalyRecent = 15 * time.Minute

// watchAlerts feeds every live snapshot into the alert engine. Pool usage comes from a
// slower loop (once a minute) and metric anomalies from one every 5 minutes, so neither
// ever delays the 1 s sampler.
func watchAlerts(ctx context.Context, log *slog.Logger, hub *live.Hub, eng *alerts.Engine, client *virt.Client, ins *insights.Engine, cephStore *ceph.Store, phys *physnet.Store, other *hypervisors.Manager, servers *admin.Watcher) {
	var mu sync.Mutex
	var pools []alerts.Pool
	var bgpDown map[string]string
	fresh := false
	anomalies := map[string]string{} // machine UUID → what is unusual right now
	var cephHealth *alerts.Ceph      // new reading of the Ceph cluster this host manages

	if cephStore != nil {
		safeGo(ctx, log, "Ceph health", func(ctx context.Context) {
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				if h := readCephHealth(ctx, cephStore); h != nil {
					mu.Lock()
					cephHealth = h
					mu.Unlock()
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}

	if phys != nil {
		safeGo(ctx, log, "BGP sessions", func(ctx context.Context) {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				down := readBGP(ctx, phys)
				mu.Lock()
				bgpDown = down
				mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}

	safeGo(ctx, log, "anomaly detection", func(ctx context.Context) {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			doms, err := client.ListDomains()
			if err != nil {
				continue
			}
			now := time.Now()
			found := map[string]string{}
			for _, d := range doms {
				if d.State != virt.StateRunning {
					continue
				}
				m := insights.Machine{UUID: d.UUID, Name: d.Name, VCPUs: d.VCPUs, Running: true}
				if msg := recentAnomaly(d.Name, ins.VMDetect(m, now), now); msg != "" {
					found[d.UUID] = msg
				}
			}
			mu.Lock()
			anomalies = found
			mu.Unlock()
		}
	})

	safeGo(ctx, log, "pool usage", func(ctx context.Context) {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			if ps, err := client.ListPools(); err == nil {
				out := make([]alerts.Pool, 0, len(ps))
				for _, p := range ps {
					free := 0.0
					if p.CapacityBytes > 0 {
						free = float64(p.AvailableBytes) / float64(p.CapacityBytes) * 100
					}
					out = append(out, alerts.Pool{Name: p.Name, Active: p.Active, FreePct: free, FreeBytes: p.AvailableBytes, TotalBytes: p.CapacityBytes})
				}
				mu.Lock()
				pools, fresh = out, true
				mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})

	hub.AddObserver(func(s live.Snapshot) {
		// A host that only manages others has no libvirt to miss.
		o := alerts.Observation{Time: s.Time, Connected: s.Connected || !virt.Installed(), HostCPU: s.Host.CPUPercent}
		if s.Host.MemTotalKiB > 0 {
			o.HostMem = float64(s.Host.MemUsedKiB) / float64(s.Host.MemTotalKiB) * 100
		}
		mu.Lock()
		for _, d := range s.Domains {
			o.Machines = append(o.Machines, alerts.Machine{UUID: d.UUID, Name: d.Name, State: string(d.State), Autostart: d.Autostart, CPU: d.CPUPercent,
				Anomaly: anomalies[d.UUID]})
		}
		if fresh {
			o.Pools, o.PoolsFresh, fresh = pools, true, false
		}
		o.Ceph, cephHealth = cephHealth, nil
		o.BGPDown = bgpDown
		mu.Unlock()
		if other != nil {
			api.PlatformsForAlerts(other, &o)
		}
		api.ServersForAlerts(servers, &o)
		eng.Observe(o)
	})
}

// readCephHealth reads the health of the Ceph cluster this host manages; nil when it
// manages none. A cluster that does not answer counts as HEALTH_ERR.
func readCephHealth(ctx context.Context, store *ceph.Store) *alerts.Ceph {
	if _, ok := store.Config(); !ok {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h, err := ceph.Health(c, ceph.Exec{})
	switch {
	case ctx.Err() != nil:
		return nil
	case err != nil:
		return &alerts.Ceph{Status: "HEALTH_ERR", Message: "Ceph does not answer: " + err.Error()}
	}
	return &alerts.Ceph{Status: h.Status, Message: h.Summary()}
}

// readBGP lists the neighbors VirtoMir configured that are not connected.
func readBGP(ctx context.Context, store *physnet.Store) map[string]string {
	cfg := store.BGP()
	if !cfg.Enabled || cfg.AppliedAS == 0 {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := physnet.Sessions(c, physnet.Exec{})
	down := map[string]string{}
	for _, n := range cfg.Neighbors {
		state := "FRR does not know it"
		if err != nil {
			state = err.Error()
		}
		for _, s := range list {
			if s.Address == n.Address {
				state = s.State
			}
		}
		if state != "Established" {
			down[n.Address] = state
		}
	}
	return down
}

// recentAnomaly describes the strongest anomaly of the last anomalyRecent, or "".
func recentAnomaly(name string, found map[string][]insights.Anomaly, now time.Time) string {
	var best *insights.Anomaly
	metric := ""
	for m, list := range found {
		for i := range list {
			a := &list[i]
			if now.Sub(a.Time) <= anomalyRecent && (best == nil || math.Abs(a.Z) > math.Abs(best.Z)) {
				best, metric = a, m
			}
		}
	}
	if best == nil {
		return ""
	}
	return fmt.Sprintf("%s: %s is %.4g, usually %.4g (robust z-score %.1f)", name, metric, best.Value, best.BaselineMedian, best.Z)
}
