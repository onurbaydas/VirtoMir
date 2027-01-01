// Package storagepolicy holds what an administrator wants of machines' storage and watches it:
// rules (copies, limits, encryption, pools, tier) with what breaks them and the correction,
// proposals to move disks between fast and slow pools by how busy they were for days, and
// temporary limits for a disk that slows its neighbours down.
package storagepolicy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/storageeff"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Rule is a set of demands; 0 and "" demand nothing.
type Rule struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Copies of the data that must exist: 2 survives the loss of one disk or host.
	Copies int `json:"copies,omitempty"`
	// MaxIOPS and MaxMBps limit each disk. MinIOPS is what each disk must be able to get: a
	// tighter limit on it breaks the rule. Nothing reserves it.
	MaxIOPS   uint64   `json:"maxIops,omitempty"`
	MaxMBps   uint64   `json:"maxMBps,omitempty"`
	MinIOPS   uint64   `json:"minIops,omitempty"`
	Encrypted bool     `json:"encrypted,omitempty"`
	Pools     []string `json:"pools,omitempty"`
	Tier      string   `json:"tier,omitempty"`
}

// Key and Label make it an item of a shared list.
func (r Rule) Key() string   { return r.ID }
func (r Rule) Label() string { return r.Name }

// Check refuses a rule that makes no sense.
func (r *Rule) Check() error {
	r.Name = strings.TrimSpace(r.Name)
	switch {
	case r.Name == "" || len(r.Name) > 80:
		return sharedstore.Invalidf("give the rule a name of at most 80 characters")
	case r.Copies < 0 || r.Copies > 5:
		return sharedstore.Invalidf("a rule asks for 1 to 5 copies")
	case r.MaxIOPS > 0 && r.MaxIOPS < 50:
		return sharedstore.Invalidf("a limit below 50 IOPS makes a machine unusable")
	case r.MaxMBps > 0 && r.MaxMBps < 1 || r.MaxMBps > 1_000_000 || r.MaxIOPS > 100_000_000:
		return sharedstore.Invalidf("the limit is out of range")
	case r.MinIOPS > 0 && r.MaxIOPS > 0 && r.MinIOPS > r.MaxIOPS:
		return sharedstore.Invalidf("the least IOPS are above the limit")
	case r.Tier != "" && !slices.Contains(storageeff.Tiers, r.Tier):
		return sharedstore.Invalidf("the tier is nvme, ssd or hdd")
	case r.Copies < 2 && r.MaxIOPS == 0 && r.MaxMBps == 0 && r.MinIOPS == 0 && !r.Encrypted && len(r.Pools) == 0 && r.Tier == "":
		return sharedstore.Invalidf("the rule asks for nothing yet")
	}
	for _, p := range r.Pools {
		if err := virt.CheckName("Pool", p); err != nil {
			return sharedstore.Invalidf("%v", err)
		}
	}
	return nil
}

// Assignment gives a rule to a machine, or to one of its disks (which then goes before the
// machine's).
type Assignment struct {
	Machine string `json:"machine"` // UUID
	Target  string `json:"target,omitempty"`
	Rule    string `json:"rule"`
}

func (a Assignment) Key() string   { return strings.ToLower(a.Machine) + "/" + a.Target }
func (a Assignment) Label() string { return a.Key() }

// PoolFacts is what is known about a pool.
type PoolFacts struct {
	Name           string `json:"name"`
	Type           string `json:"type"`
	Tier           string `json:"tier,omitempty"`
	Copies         int    `json:"copies"` // 0: not known
	AvailableBytes uint64 `json:"availableBytes"`
	Files          bool   `json:"files"` // disks can be moved into it while machines run
	Active         bool   `json:"active"`
}

// What breaks a rule.
const (
	KindCopies  = "copies"
	KindLimit   = "limit"
	KindMinimum = "minimum"
	KindCrypt   = "encryption"
	KindPool    = "pool"
	KindTier    = "tier"
	KindUnknown = "unknown"
)

// Fix is the correction VirtoMir can make.
type Fix struct {
	Action string           `json:"action"` // move, limit or encrypt
	Pool   string           `json:"pool,omitempty"`
	Limit  *virt.DiskIoTune `json:"limit,omitempty"`
	// Off: the machine has to be shut down for it.
	Off bool `json:"off,omitempty"`
}

// Violation is one demand a disk does not meet.
type Violation struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Fix  *Fix   `json:"fix,omitempty"`
	// Why there is no Fix.
	Hint string `json:"hint,omitempty"`
}

// Verdict is one disk against its rule.
type Verdict struct {
	virt.DiskPlace
	Rule       string      `json:"rule"`
	RuleName   string      `json:"ruleName"`
	Violations []Violation `json:"violations"`
}

// RuleFor is the rule of a disk: its own, or its machine's.
func RuleFor(rules []Rule, as []Assignment, machine, target string) (Rule, bool) {
	id := ""
	for _, a := range as {
		if !strings.EqualFold(a.Machine, machine) {
			continue
		}
		if a.Target == target {
			id = a.Rule
			break
		}
		if a.Target == "" {
			id = a.Rule
		}
	}
	i := slices.IndexFunc(rules, func(r Rule) bool { return r.ID == id })
	if id == "" || i < 0 {
		return Rule{}, false
	}
	return rules[i], true
}

// fits tells whether a pool meets what a rule asks of the place.
func (r Rule) fits(p PoolFacts) bool {
	return (len(r.Pools) == 0 || slices.Contains(r.Pools, p.Name)) && (r.Tier == "" || r.Tier == p.Tier) && (r.Copies < 2 || p.Copies >= r.Copies)
}

// room is what stays free in a pool after a disk moved in.
func room(p PoolFacts) uint64 { return max(p.AvailableBytes/10, 5<<30) }

func (r Rule) bestPool(pools []PoolFacts, d virt.DiskPlace) string {
	best := -1
	for i, p := range pools {
		if p.Name == d.Pool || !p.Active || !p.Files || !r.fits(p) || p.AvailableBytes < d.CapacityBytes+room(p) {
			continue
		}
		if best < 0 || p.AvailableBytes > pools[best].AvailableBytes {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return pools[best].Name
}

// Judge holds a disk against a rule.
func Judge(r Rule, d virt.DiskPlace, pools []PoolFacts) Verdict {
	v := Verdict{DiskPlace: d, Rule: r.ID, RuleName: r.Name, Violations: []Violation{}}
	add := func(x Violation) { v.Violations = append(v.Violations, x) }
	var here PoolFacts
	if i := slices.IndexFunc(pools, func(p PoolFacts) bool { return p.Name == d.Pool }); i >= 0 {
		here = pools[i]
	}
	move := func(kind, text string) {
		x := Violation{Kind: kind, Text: text}
		if p := r.bestPool(pools, d); p != "" {
			x.Fix = &Fix{Action: "move", Pool: p}
		} else {
			x.Hint = "No started file pool here meets the whole rule and has room for the disk."
		}
		add(x)
	}
	if len(r.Pools) > 0 && !slices.Contains(r.Pools, d.Pool) {
		move(KindPool, fmt.Sprintf("It is in %s; allowed: %s.", orNone(d.Pool), strings.Join(r.Pools, ", ")))
	}
	if r.Tier != "" && here.Tier != r.Tier {
		move(KindTier, fmt.Sprintf("Its pool is of tier %s, not %s.", orNone(here.Tier), r.Tier))
	}
	if r.Copies >= 2 {
		switch {
		case here.Copies == 0:
			x := Violation{Kind: KindUnknown, Text: fmt.Sprintf("How many copies pool %s keeps is not known.", orNone(d.Pool)), Hint: "Say how many copies the pool keeps under Pools."}
			add(x)
		case here.Copies < r.Copies:
			move(KindCopies, fmt.Sprintf("Its pool keeps %d copies, %d are asked for.", here.Copies, r.Copies))
		}
	}
	have := virt.DiskIoTune{}
	if d.IoTune != nil {
		have = *d.IoTune
	}
	want := have
	if r.MaxIOPS > 0 && (have.TotalIopsSec == 0 || have.TotalIopsSec > r.MaxIOPS) {
		want.TotalIopsSec, want.ReadIopsSec, want.WriteIopsSec, want.TotalIopsSecMax = r.MaxIOPS, 0, 0, 0
	}
	if bps := r.MaxMBps * 1_000_000; bps > 0 && (have.TotalBytesSec == 0 || have.TotalBytesSec > bps) {
		want.TotalBytesSec, want.ReadBytesSec, want.WriteBytesSec, want.TotalBytesSecMax = bps, 0, 0, 0
	}
	if want != have {
		w := want
		add(Violation{Kind: KindLimit, Text: "Its speed limit is missing or higher than the rule allows.", Fix: &Fix{Action: "limit", Limit: &w}})
	}
	if low := have.TotalIopsSec; r.MinIOPS > 0 && low > 0 && low < r.MinIOPS {
		w := want
		w.TotalIopsSec, w.TotalIopsSecMax = r.MaxIOPS, 0
		add(Violation{Kind: KindMinimum, Text: fmt.Sprintf("It is limited to %d IOPS; it must be able to get %d.", low, r.MinIOPS), Fix: &Fix{Action: "limit", Limit: &w}})
	}
	if r.Encrypted && d.KeyID == "" {
		x := Violation{Kind: KindCrypt, Text: "It is not encrypted."}
		if here.Files && (d.Format == "qcow2" || d.Format == "raw") {
			x.Fix = &Fix{Action: "encrypt", Off: true}
		} else {
			x.Hint = "Only image files in directory, file system and NFS pools can be encrypted."
		}
		add(x)
	}
	return v
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
