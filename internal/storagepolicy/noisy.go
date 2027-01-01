package storagepolicy

import (
	"fmt"
	"slices"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Noisy limits a disk for a while when it slows the others in its pool down.
type Noisy struct {
	Mode string `json:"mode"`
	// SlowMs: neighbours that wait less than this are never called slow.
	SlowMs float64 `json:"slowMs"`
	// Factor: how many times slower than usual the neighbours must be.
	Factor float64 `json:"factor"`
	// Seconds it must go on before anything happens, and minutes a limit stays at least.
	Seconds int `json:"seconds"`
	Minutes int `json:"minutes"`
}

// DefaultNoisy does nothing until it is switched on.
func DefaultNoisy() Noisy { return Noisy{Mode: Off, SlowMs: 20, Factor: 3, Seconds: 60, Minutes: 10} }

// Check refuses settings that would limit machines for nothing.
func (n Noisy) Check() error {
	if err := checkMode(n.Mode); err != nil {
		return err
	}
	if n.SlowMs < 1 || n.SlowMs > 10_000 || n.Factor < 1.5 || n.Factor > 100 || n.Seconds < 20 || n.Seconds > 3600 || n.Minutes < 1 || n.Minutes > 1440 {
		return sharedstore.Invalidf("slow is 1 to 10000 ms and 1.5 to 100 times the usual, for 20 to 3600 seconds; a limit stays 1 to 1440 minutes")
	}
	return nil
}

// Load is what one disk does right now.
type Load struct {
	Machine, Name, Target, Pool string
	IOPS, Bps, LatencyMs        float64
}

// Cap is a limit that is, or should be, set.
type Cap struct {
	Machine string          `json:"machine"`
	Name    string          `json:"name"`
	Target  string          `json:"target"`
	Pool    string          `json:"pool"`
	Since   time.Time       `json:"since"`
	Limit   virt.DiskIoTune `json:"limit"`
	// Before are the disk's own limits, which come back.
	Before virt.DiskIoTune `json:"before"`
	Reason string          `json:"reason"`
}

// Step is what the watcher wants done.
type Step struct {
	Release bool
	Cap     Cap
}

type poolState struct {
	usual     float64 // the neighbours' latency when nothing is wrong
	samples   int
	slowSince time.Time
	suspect   string
	calmSince time.Time
}

// Watcher finds the disks that slow others down. Feed it every few seconds.
type Watcher struct{ pools map[string]*poolState }

// latencyOf is the average wait of disks other than skip, by their requests.
func latencyOf(loads []Load, skip string) (ms float64, disks int) {
	var sum, n float64
	for _, l := range loads {
		if DiskID(l.Machine, l.Target) == skip || l.IOPS < 1 || l.LatencyMs <= 0 {
			continue
		}
		sum, n, disks = sum+l.LatencyMs*l.IOPS, n+l.IOPS, disks+1
	}
	if n == 0 {
		return 0, 0
	}
	return sum / n, disks
}

// Observe takes one sample and the limits that are set, and says what to change.
func (w *Watcher) Observe(cfg Noisy, now time.Time, loads []Load, limitOf func(machine, target string) virt.DiskIoTune, active []Cap) []Step {
	if w.pools == nil {
		w.pools = map[string]*poolState{}
	}
	byPool := map[string][]Load{}
	for _, l := range loads {
		if l.Pool != "" {
			byPool[l.Pool] = append(byPool[l.Pool], l)
		}
	}
	var steps []Step
	for _, c := range active {
		if _, ok := byPool[c.Pool]; !ok || !slices.ContainsFunc(loads, func(l Load) bool { return DiskID(l.Machine, l.Target) == DiskID(c.Machine, c.Target) }) {
			steps = append(steps, Step{Release: true, Cap: c}) // off, or moved away
		}
	}
	for pool, ls := range byPool {
		st := w.pools[pool]
		if st == nil {
			st = &poolState{}
			w.pools[pool] = st
		}
		i := slices.IndexFunc(active, func(c Cap) bool { return c.Pool == pool })
		if i >= 0 && !slices.ContainsFunc(steps, func(s Step) bool { return s.Cap == active[i] }) {
			// A limit is set: it goes when the neighbours are well again for a minute.
			c := active[i]
			ms, _ := latencyOf(ls, DiskID(c.Machine, c.Target))
			if ms > max(cfg.SlowMs, st.usual*cfg.Factor)*0.7 {
				st.calmSince = time.Time{}
				// Limiting it did not help: after three times as long it is not the culprit.
				if now.Sub(c.Since) > 3*time.Duration(cfg.Minutes)*time.Minute {
					steps = append(steps, Step{Release: true, Cap: c})
				}
				continue
			}
			if st.calmSince.IsZero() {
				st.calmSince = now
			}
			if now.Sub(c.Since) >= time.Duration(cfg.Minutes)*time.Minute && now.Sub(st.calmSince) >= time.Minute {
				steps = append(steps, Step{Release: true, Cap: c})
				st.slowSince = time.Time{}
			}
			continue
		}
		st.calmSince = time.Time{}
		// The busiest disk, and whether it does most of the pool's work.
		var iops, bps float64
		top := ls[0]
		share := func(l Load) float64 { return max(ratio(l.IOPS, iops), ratio(l.Bps, bps)) }
		for _, l := range ls {
			iops, bps = iops+l.IOPS, bps+l.Bps
		}
		for _, l := range ls {
			if share(l) > share(top) {
				top = l
			}
		}
		id := DiskID(top.Machine, top.Target)
		ms, others := latencyOf(ls, id)
		if others == 0 {
			st.slowSince = time.Time{}
			continue // nobody to disturb
		}
		slow := st.samples >= 12 && ms >= cfg.SlowMs && ms >= st.usual*cfg.Factor && share(top) >= 0.6
		if !slow {
			st.slowSince = time.Time{}
			if st.samples < 1000 {
				st.samples++
			}
			// Learn quickly at first, then slowly; a slow spell hardly counts.
			st.usual += (min(ms, max(st.usual*2, 1)) - st.usual) / float64(min(st.samples, 200))
			continue
		}
		if st.slowSince.IsZero() || st.suspect != id {
			st.slowSince, st.suspect = now, id
		}
		if now.Sub(st.slowSince) < time.Duration(cfg.Seconds)*time.Second {
			continue
		}
		before := limitOf(top.Machine, top.Target)
		limit := before
		// Half of what it does now, never so little that it stops working.
		if ratio(top.IOPS, iops) >= ratio(top.Bps, bps) {
			limit.TotalIopsSec, limit.ReadIopsSec, limit.WriteIopsSec, limit.TotalIopsSecMax = tighter(before.TotalIopsSec, max(uint64(top.IOPS/2), 100)), 0, 0, 0
		} else {
			limit.TotalBytesSec, limit.ReadBytesSec, limit.WriteBytesSec, limit.TotalBytesSecMax = tighter(before.TotalBytesSec, max(uint64(top.Bps/2), 5_000_000)), 0, 0, 0
		}
		if limit == before {
			continue
		}
		steps = append(steps, Step{Cap: Cap{Machine: top.Machine, Name: top.Name, Target: top.Target, Pool: pool, Since: now, Limit: limit, Before: before,
			Reason: fmt.Sprintf("Other disks in %s waited %.0f ms instead of %.0f ms while %s %s did %.0f %% of the pool's work (%.0f IOPS, %.0f MB/s).",
				pool, ms, st.usual, top.Name, top.Target, share(top)*100, top.IOPS, top.Bps/1e6)}})
		st.slowSince = time.Time{}
	}
	return steps
}

func tighter(have, want uint64) uint64 {
	if have > 0 {
		return min(have, want)
	}
	return want
}

func ratio(a, b float64) float64 {
	if b <= 0 {
		return 0
	}
	return a / b
}
