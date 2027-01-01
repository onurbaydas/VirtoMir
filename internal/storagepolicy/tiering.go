package storagepolicy

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/storageeff"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Modes of an automatism.
const (
	Off     = "off"
	Propose = "propose"
	Auto    = "auto"
)

func checkMode(m string) error {
	if m != Off && m != Propose && m != Auto {
		return sharedstore.Invalidf("the mode is off, propose or auto")
	}
	return nil
}

// Tiering moves busy disks up and idle ones down.
type Tiering struct {
	Mode string `json:"mode"`
	// Days that are looked at (1 to 7, the finest history kept that long).
	Days int `json:"days"`
	// HotIOPS and ColdIOPS: a disk whose average is above the first goes one tier up, below the
	// second one down. The gap between them keeps it from going back and forth.
	HotIOPS  float64 `json:"hotIops"`
	ColdIOPS float64 `json:"coldIops"`
	// From and To are the hours (local time) in which disks are moved; equal: all day.
	From int `json:"from"`
	To   int `json:"to"`
	// PerNight is how many disks are moved within 24 hours, one after the other; RestDays is how
	// long a moved disk stays where it is.
	PerNight int `json:"perNight"`
	RestDays int `json:"restDays"`
}

// DefaultTiering proposes nothing until it is switched on.
func DefaultTiering() Tiering {
	return Tiering{Mode: Off, Days: 7, HotIOPS: 200, ColdIOPS: 10, From: 1, To: 5, PerNight: 3, RestDays: 7}
}

// Check refuses settings that would move disks back and forth.
func (t Tiering) Check() error {
	switch {
	case checkMode(t.Mode) != nil:
		return checkMode(t.Mode)
	case t.Days < 1 || t.Days > 7:
		return sharedstore.Invalidf("look at 1 to 7 days")
	case t.ColdIOPS < 0 || t.HotIOPS < 2*t.ColdIOPS || t.HotIOPS < 1:
		return sharedstore.Invalidf("the IOPS of a busy disk must be at least twice those of an idle one")
	case t.From < 0 || t.From > 23 || t.To < 0 || t.To > 23:
		return sharedstore.Invalidf("the hours are 0 to 23")
	case t.PerNight < 1 || t.PerNight > 50 || t.RestDays < 1 || t.RestDays > 365:
		return sharedstore.Invalidf("move 1 to 50 disks a day and leave each where it is for 1 to 365 days")
	}
	return nil
}

// Open tells whether disks may be moved at this hour.
func (t Tiering) Open(now time.Time) bool {
	h := now.Hour()
	switch {
	case t.From == t.To:
		return true
	case t.From < t.To:
		return h >= t.From && h < t.To
	}
	return h >= t.From || h < t.To
}

// Heat is how busy a disk was.
type Heat struct {
	Average float64 `json:"average"` // IOPS
	Peak    float64 `json:"peak"`
	// Covered is the share of the time there is data for (0 to 1): a machine that is off has none.
	Covered float64 `json:"covered"`
}

// HeatOf sums up a series (nil: no data).
func HeatOf(vals []*float64) Heat {
	var h Heat
	n := 0
	for _, v := range vals {
		if v != nil {
			n++
			h.Average += *v
			h.Peak = max(h.Peak, *v)
		}
	}
	if n > 0 {
		h.Average /= float64(n)
		h.Covered = float64(n) / float64(len(vals))
	}
	return h
}

// Move is a disk that is better kept elsewhere.
type Move struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	Target  string `json:"target"`
	From    string `json:"from"`
	To      string `json:"to"`
	Tier    string `json:"tier"`
	Reason  string `json:"reason"`
	Heat    Heat   `json:"heat"`
}

// DiskID names a disk in maps.
func DiskID(machine, target string) string { return strings.ToLower(machine) + "/" + target }

// PlanMoves proposes moves, the ones that gain most first. moved is when each disk last moved.
func PlanMoves(t Tiering, disks []virt.DiskPlace, pools []PoolFacts, heat map[string]Heat, moved map[string]time.Time, ruleOf func(machine, target string) (Rule, bool), now time.Time) []Move {
	out := []Move{}
	free := map[string]uint64{}
	for _, p := range pools {
		free[p.Name] = p.AvailableBytes
	}
	type cand struct {
		d  virt.DiskPlace
		h  Heat
		up bool
	}
	var cands []cand
	for _, d := range disks {
		h, ok := heat[DiskID(d.Machine, d.Target)]
		// Half of the time must be known: a machine that ran for an hour proves nothing.
		if !ok || h.Covered < 0.5 || now.Sub(moved[DiskID(d.Machine, d.Target)]) < time.Duration(t.RestDays)*24*time.Hour {
			continue
		}
		if h.Average >= t.HotIOPS {
			cands = append(cands, cand{d, h, true})
		} else if h.Average <= t.ColdIOPS && h.Peak < t.HotIOPS*5 {
			cands = append(cands, cand{d, h, false})
		}
	}
	slices.SortStableFunc(cands, func(a, b cand) int {
		if a.up != b.up {
			if a.up {
				return 1 // idle disks first: they make room on the fast pools
			}
			return -1
		}
		if a.h.Average > b.h.Average {
			return -1
		}
		return 1
	})
	for _, c := range cands {
		i := slices.IndexFunc(pools, func(p PoolFacts) bool { return p.Name == c.d.Pool })
		if i < 0 || pools[i].Tier == "" {
			continue
		}
		at := slices.Index(storageeff.Tiers, pools[i].Tier)
		rule, ruled := ruleOf(c.d.Machine, c.d.Target)
		if ruled && rule.Tier != "" {
			continue // the rule decides, not the load
		}
		// The next tier that exists in the wanted direction.
		step, word := 1, "idle"
		if c.up {
			step, word = -1, "busy"
		}
		for ti := at + step; ti >= 0 && ti < len(storageeff.Tiers); ti += step {
			best := ""
			for _, p := range pools {
				if p.Tier != storageeff.Tiers[ti] || !p.Active || !p.Files || ruled && !rule.fits(p) || free[p.Name] < c.d.CapacityBytes+room(p) {
					continue
				}
				if best == "" || free[p.Name] > free[best] {
					best = p.Name
				}
			}
			if best == "" {
				continue
			}
			free[best] -= c.d.CapacityBytes
			out = append(out, Move{Machine: c.d.Machine, Name: c.d.Name, Target: c.d.Target, From: c.d.Pool, To: best, Tier: storageeff.Tiers[ti], Heat: c.h,
				Reason: fmt.Sprintf("It was %s: %.0f IOPS on average in %d days, %.0f at most.", word, c.h.Average, t.Days, c.h.Peak)})
			break
		}
	}
	return out
}
