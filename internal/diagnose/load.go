package diagnose

import (
	"math"
	"time"

	"github.com/onurbaydas/virtomir/internal/insights"
	"github.com/onurbaydas/virtomir/internal/live"
)

// Load is what a machine did on average over the last minute.
type Load struct {
	Samples            int
	CPU                float64   // percent of its vCPUs
	VCPU               []float64 // percent of each
	Disks              map[string]DiskLoad
	NICs               map[string]NICLoad // by host interface
	GuestUsed, GuestOf uint64             // KiB, as the guest reports it; 0: it does not
}

// DiskLoad is one disk's traffic.
type DiskLoad struct {
	ReadBps, WriteBps   float64
	ReadIOPS, WriteIOPS float64
	LatencyMs           float64 // per request
}

func (d DiskLoad) bps() float64  { return d.ReadBps + d.WriteBps }
func (d DiskLoad) iops() float64 { return d.ReadIOPS + d.WriteIOPS }

// NICLoad is one adapter's traffic, seen from the guest.
type NICLoad struct{ RxBps, TxBps, Problems float64 }

// HostLoad is the host's.
type HostLoad struct {
	Samples             int
	CPU                 float64
	MemKiB, UsedKiB     uint64
	DiskBps, RxBps, TxB float64
}

// Mem is the host's memory in use, in percent.
func (h HostLoad) Mem() float64 {
	if h.MemKiB == 0 {
		return 0
	}
	return float64(h.UsedKiB) * 100 / float64(h.MemKiB)
}

// Average puts the live view's last snapshots together.
func Average(snaps []live.Snapshot) (HostLoad, map[string]Load) {
	h, out := HostLoad{}, map[string]Load{}
	type lat struct{ sum, n float64 }
	lats := map[string]map[string]lat{}
	for _, s := range snaps {
		if !s.Connected {
			continue
		}
		h.Samples++
		h.CPU += s.Host.CPUPercent
		h.MemKiB, h.UsedKiB = s.Host.MemTotalKiB, s.Host.MemUsedKiB
		if io := s.Host.IO; io != nil {
			h.DiskBps += io.DiskReadBps + io.DiskWriteBps
			h.RxBps += io.NetRxBps
			h.TxB += io.NetTxBps
		}
		for _, d := range s.Domains {
			l, ok := out[d.UUID]
			if !ok {
				l = Load{Disks: map[string]DiskLoad{}, NICs: map[string]NICLoad{}}
				lats[d.UUID] = map[string]lat{}
			}
			l.Samples++
			l.CPU += d.CPUPercent
			for i, v := range d.VCPUPercent {
				if i >= len(l.VCPU) {
					l.VCPU = append(l.VCPU, 0)
				}
				l.VCPU[i] += v
			}
			for _, k := range d.Disks {
				a := l.Disks[k.Name]
				a.ReadBps += k.ReadBps
				a.WriteBps += k.WriteBps
				a.ReadIOPS += k.ReadIops
				a.WriteIOPS += k.WriteIops
				l.Disks[k.Name] = a
				m := lats[d.UUID][k.Name]
				m.sum += k.ReadLatencyMs*k.ReadIops + k.WriteLatencyMs*k.WriteIops
				m.n += k.ReadIops + k.WriteIops
				lats[d.UUID][k.Name] = m
			}
			for _, n := range d.Nets {
				a := l.NICs[n.Name]
				a.RxBps += n.RxBps
				a.TxBps += n.TxBps
				a.Problems += n.ProblemsPs
				l.NICs[n.Name] = a
			}
			if d.GuestMemTotalKiB > 0 {
				l.GuestUsed, l.GuestOf = d.GuestMemUsedKiB, d.GuestMemTotalKiB
			}
			out[d.UUID] = l
		}
	}
	if n := float64(h.Samples); n > 0 {
		h.CPU, h.DiskBps, h.RxBps, h.TxB = h.CPU/n, h.DiskBps/n, h.RxBps/n, h.TxB/n
	}
	for id, l := range out {
		n := float64(l.Samples)
		l.CPU /= n
		for i := range l.VCPU {
			l.VCPU[i] /= n
		}
		for k, a := range l.Disks {
			a.ReadBps, a.WriteBps, a.ReadIOPS, a.WriteIOPS = a.ReadBps/n, a.WriteBps/n, a.ReadIOPS/n, a.WriteIOPS/n
			if m := lats[id][k]; m.n > 0 {
				a.LatencyMs = m.sum / m.n
			}
			l.Disks[k] = a
		}
		for k, a := range l.NICs {
			l.NICs[k] = NICLoad{a.RxBps / n, a.TxBps / n, a.Problems / n}
		}
		out[id] = l
	}
	return h, out
}

// Usual is a machine's normal level of a metric over the last day and since when it is above it.
type Usual struct {
	Median float64
	Since  time.Time // zero: it is not above
}

// UsualOf reads it from the metric history. floor is the least rise that counts as a change.
func UsualOf(pts []insights.Point, floor float64, now time.Time) Usual {
	var vals []float64
	for _, p := range pts {
		if !math.IsNaN(p.V) {
			vals = append(vals, p.V)
		}
	}
	u := Usual{Median: insights.Median(vals)}
	if len(pts) < 30 { // half an hour of minutes is no "usual"
		return u
	}
	high := func(v float64) bool { return v >= max(2*u.Median, u.Median+floor) }
	quiet := 0 // a short dip does not end the episode
	for i := len(pts) - 1; i >= 0; i-- {
		if high(pts[i].V) {
			u.Since, quiet = pts[i].T, 0
			continue
		}
		if quiet++; quiet >= 5 {
			break
		}
	}
	if !u.Since.IsZero() && now.Sub(pts[len(pts)-1].T) > 10*time.Minute {
		u.Since = time.Time{} // no current samples
	}
	return u
}
