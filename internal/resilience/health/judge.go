package health

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"time"
)

// Urgency is how soon somebody has to act.
type Urgency string

const (
	Now   Urgency = "now"   // it is failing
	Days  Urgency = "days"  // within days
	Weeks Urgency = "weeks" // plan it
	Watch Urgency = "watch" // nothing to do yet
)

func rank(u Urgency) int { return slices.Index([]Urgency{Now, Days, Weeks, Watch}, u) }

// Finding is one thing that will probably fail, or has.
type Finding struct {
	ID      string  `json:"id"`
	Part    string  `json:"part"`
	Name    string  `json:"name"`
	Urgency Urgency `json:"urgency"`
	// Text is one sentence: what, why and what to do.
	Text string `json:"text"`
	// HostAtRisk: the machines on this host are in danger, not only this part. Such a
	// finding that is urgent now may empty the host.
	HostAtRisk bool `json:"hostAtRisk"`
	// Key names the series behind it, for the chart.
	Key   string    `json:"key"`
	Since time.Time `json:"since"`
	// Gone estimates when it is used up, where that can be calculated (wear).
	Gone *time.Time `json:"gone,omitempty"`
}

type judge struct {
	now    time.Time
	series map[string]Series
	seen   map[string]Reading
	out    []Finding
}

func (j *judge) say(r Reading, id string, u Urgency, atRisk bool, format string, a ...any) *Finding {
	j.out = append(j.out, Finding{ID: r.Part + "/" + r.Device + "/" + id, Part: r.Part, Name: r.Name, Urgency: u, HostAtRisk: atRisk,
		Text: fmt.Sprintf(format, a...), Key: r.Key(), Since: j.now})
	return &j.out[len(j.out)-1]
}

func (j *judge) growth(r Reading, d time.Duration) float64 {
	return j.series[r.Key()].Growth(j.now.Add(-d))
}

// value of another number of the same part.
func (j *judge) other(r Reading, metric string) (Reading, bool) {
	r.Metric = metric
	x, ok := j.seen[r.Key()]
	return x, ok
}

// Judge says what a look and the series up to it mean, most urgent first.
func Judge(l Look, series map[string]Series) []Finding {
	j := &judge{now: l.At, series: series, seen: map[string]Reading{}}
	for _, r := range l.Readings {
		j.seen[r.Key()] = r
	}
	for _, r := range l.Readings {
		switch r.Part {
		case Disk:
			j.disk(r)
		case Memory:
			j.memory(r)
		case Cooling:
			j.cooling(r)
		case Power:
			j.power(r)
		case Pool:
			j.pool(r)
		case Link:
			j.link(r)
		}
	}
	slices.SortStableFunc(j.out, func(a, b Finding) int { return cmp.Compare(rank(a.Urgency), rank(b.Urgency)) })
	if j.out == nil {
		return []Finding{}
	}
	return j.out
}

func n(v float64) string { return fmt.Sprintf("%.0f", v) }

func (j *judge) disk(r Reading) {
	switch r.Metric {
	case "failing":
		if r.Value > 0 {
			j.say(r, "failing", Now, true, "%s reports itself that it is failing: move the data off it and replace it now.", r.Name)
		}
	case "warning": // NVMe critical warning: bits
		bits := int(r.Value)
		switch {
		case bits&8 != 0:
			j.say(r, "failing", Now, true, "%s has gone read-only, which NVMe disks do at the end of their life: replace it now.", r.Name)
		case bits&(4|32) != 0:
			j.say(r, "failing", Now, true, "%s reports that it is no longer reliable: move the data off it and replace it now.", r.Name)
		case bits&1 != 0:
			j.say(r, "spare", Days, true, "%s has almost no spare blocks left: replace it within days.", r.Name)
		case bits&16 != 0:
			j.say(r, "backup", Weeks, false, "The power-loss protection of %s has failed: a power cut can lose data that was just written.", r.Name)
		}
	case "spare":
		if w, ok := j.other(r, "warning"); ok && int(w.Value)&1 != 0 {
			return
		}
		if r.Limit > 0 && r.Value <= r.Limit {
			j.say(r, "spare", Days, true, "%s has %s %% of its spare blocks left, its own limit is %s %%: replace it within days.", r.Name, n(r.Value), n(r.Limit))
		}
	case "pending", "uncorrectable":
		if r.Value == 0 {
			return
		}
		if r.Metric == "uncorrectable" {
			if p, ok := j.other(r, "pending"); ok && p.Value > 0 {
				return // the same sectors, said once
			}
		}
		if g := j.growth(r, week); g > 0 {
			j.say(r, "sectors", Days, true, "%s cannot read %s sectors and %s of them are from the last 7 days: it will probably fail soon, replace it within days.", r.Name, n(r.Value), n(math.Min(g, r.Value)))
			return
		}
		j.say(r, "sectors", Weeks, false, "%s cannot read %s sectors, not more than a week ago: plan its replacement and check that there is a backup.", r.Name, n(r.Value))
	case "reallocated":
		if r.Value == 0 {
			return
		}
		switch g := j.growth(r, week); {
		case g >= 10 || g > 0 && r.Value-g > 0 && g >= r.Value-g:
			j.say(r, "reallocated", Days, true, "%s replaced %s bad sectors in the last 7 days (%s in all): it is wearing out fast, replace it within days.", r.Name, n(g), n(r.Value))
		case g > 0:
			j.say(r, "reallocated", Weeks, false, "%s replaced %s bad sectors in the last 7 days (%s in all): plan its replacement.", r.Name, n(g), n(r.Value))
		default:
			j.say(r, "reallocated", Watch, false, "%s has %s replaced sectors, but the number is not growing.", r.Name, n(r.Value))
		}
	case "unreadable", "media":
		switch g := j.growth(r, week); {
		case g >= 10:
			j.say(r, "unreadable", Days, true, "%s failed to read data %s times in the last 7 days: replace it within days.", r.Name, n(g))
		case g > 0:
			j.say(r, "unreadable", Weeks, false, "%s failed to read data %s times in the last 7 days: check its backup and plan its replacement.", r.Name, n(g))
		}
	case "cable":
		if g := j.growth(r, week); g >= 5 {
			j.say(r, "cable", Weeks, false, "%s had %s transfer errors in the last 7 days: the cable or the backplane is probably bad, not the disk.", r.Name, n(g))
		}
	case "wear":
		j.wear(r)
	case "temperature":
		if r.Limit > 0 && r.Value >= r.Limit {
			j.say(r, "temperature", Days, false, "%s is %s °C, too hot for a disk: check the airflow, heat shortens its life.", r.Name, n(r.Value))
		}
	}
}

// wear is the one number whose end can be calculated.
func (j *judge) wear(r Reading) {
	if r.Value >= 100 {
		j.say(r, "wear", Weeks, false, "%s has used up the writes it was built for: it may run on for long, but replace it soon.", r.Name)
		return
	}
	s := j.series[r.Key()]
	if s.span() >= 14*24*time.Hour {
		if perDay := s.slope(); perDay > 0.001 {
			days := (100 - r.Value) / perDay
			if days <= 365 {
				u := Watch
				if days <= 60 {
					u = Weeks
				}
				gone := j.now.Add(time.Duration(days*24) * time.Hour).Truncate(24 * time.Hour)
				f := j.say(r, "wear", u, false, "%s has %s %% of its writes used; at the speed of the last months it is used up around %s.", r.Name, n(r.Value), gone.Format("2 January 2006"))
				f.Gone = &gone
				return
			}
		}
	}
	if r.Value >= 90 {
		j.say(r, "wear", Watch, false, "%s has used %s %% of the writes it was built for.", r.Name, n(r.Value))
	}
}

func (j *judge) memory(r Reading) {
	switch r.Metric {
	case "uncorrected":
		if g := j.growth(r, week); g > 0 {
			j.say(r, "uncorrected", Now, true, "Memory module %s had %s errors ECC could not correct in the last 7 days: machines can crash or keep wrong data, replace it now.", r.Name, n(g))
		} else if len(j.series[r.Key()]) == 1 && r.Value > 0 {
			j.say(r, "uncorrected", Days, true, "Memory module %s has had %s errors ECC could not correct since this host started: replace it within days.", r.Name, n(r.Value))
		}
	case "corrected":
		if u, ok := j.other(r, "uncorrected"); ok && j.growth(u, week) > 0 {
			return
		}
		last, all := j.growth(r, recent), j.growth(r, month)
		usual := (all - last) / 29
		switch {
		case last >= 1000:
			j.say(r, "corrected", Days, true, "Memory module %s had %s corrected errors in the last 24 hours: it will probably fail, replace it within days.", r.Name, n(last))
		case last >= 10 && last > 3*usual:
			j.say(r, "corrected", Weeks, false, "Memory module %s had %s corrected errors in the last 24 hours, more than before: it is probably starting to fail, plan its replacement.", r.Name, n(last))
		case all >= 50:
			j.say(r, "corrected", Watch, false, "Memory module %s had %s corrected errors in the last 30 days; ECC repaired all of them.", r.Name, n(all))
		}
	}
}

func (j *judge) cooling(r Reading) {
	s := j.series[r.Key()]
	switch r.Metric {
	case "temperature":
		if r.Limit > 0 && r.Value >= r.Limit {
			j.say(r, "hot", Now, true, "%s is %s °C and its limit is %s °C: the host slows down or switches itself off, check fans and airflow now.", r.Name, n(r.Value), n(r.Limit))
			return
		}
		now, ok1 := s.mean(j.now.Add(-3*24*time.Hour), j.now.Add(time.Second), 24)
		before, ok2 := s.mean(j.now.Add(-60*24*time.Hour), j.now.Add(-14*24*time.Hour), 10)
		if ok1 && ok2 && now-before >= 8 {
			u, tail := Watch, "clean the filters and check the fans"
			if r.Limit > 0 && r.Limit-now < 15 {
				u, tail = Weeks, "clean the filters and check the fans before it reaches its limit of "+n(r.Limit)+" °C"
			}
			j.say(r, "warmer", u, false, "%s is %s °C warmer than some weeks ago (%s °C now): %s.", r.Name, n(now-before), n(now), tail)
		}
	case "fan":
		if len(s) < 24 { // not enough to know what is usual
			return
		}
		usual := make([]float64, 0, len(s))
		lowest := math.Inf(1)
		for _, p := range s[:len(s)-1] {
			usual = append(usual, p.V)
			lowest = min(lowest, p.V)
		}
		slices.Sort(usual)
		mid := usual[len(usual)/2]
		switch {
		case r.Value == 0 && lowest > 200: // a fan that stops when it is cool has been at 0 before
			j.say(r, "stopped", Days, false, "The fan %s has stopped; it always ran at about %s RPM: replace it within days, and watch the temperatures until then.", r.Name, n(mid))
		case mid > 500 && r.Value > 0 && r.Value < lowest*0.7:
			j.say(r, "slow", Weeks, false, "The fan %s runs at %s RPM, slower than ever before (usually %s): its bearing is probably worn, plan its replacement.", r.Name, n(r.Value), n(mid))
		}
	case "alarm":
		if r.Value == 0 {
			return
		}
		if t, ok := j.other(r, "temperature"); ok {
			j.say(r, "alarm", Now, true, "The server reports %s as critical (%s °C): check fans and airflow now.", r.Name, n(t.Value))
		} else if f, ok := j.other(r, "fan"); ok {
			j.say(r, "alarm", Days, false, "The server reports the fan %s as critical (%s RPM): replace it within days.", r.Name, n(f.Value))
		}
	}
}

func (j *judge) power(r Reading) {
	if r.Value == 0 {
		return
	}
	left := 0
	for _, x := range j.seen {
		if x.Part == Power && x.Device != r.Device && x.Value == 0 {
			left++
		}
	}
	rest := "the host now hangs on the other one, replace it within days"
	if left == 0 {
		rest = "no healthy one is left"
	}
	u, atRisk := Days, false
	if left == 0 {
		u, atRisk = Now, true
	}
	if r.Value >= 2 {
		j.say(r, "supply", u, atRisk, "The power supply %s has failed: %s.", r.Name, rest)
		return
	}
	j.say(r, "supply", u, atRisk, "The power supply %s has no power or is about to fail: check its cable and the circuit; %s.", r.Name, rest)
}

func (j *judge) pool(r Reading) {
	switch r.Metric {
	case "state", "degraded":
		switch {
		case r.Value == 0:
		case r.Metric == "state" && r.Value >= 2:
			j.say(r, "state", Now, true, "The pool %s has failed: the machines on it have no disks, bring its devices back now.", r.Name)
		default:
			j.say(r, "state", Days, true, "The pool %s runs without its full redundancy: one more broken disk can lose it, replace the missing disk within days.", r.Name)
		}
	case "errors":
		switch g := j.growth(r, week); {
		case g >= 10:
			j.say(r, "errors", Days, false, "The disk %s made %s errors in the last 7 days that the pool had to repair: replace it, or check its cable, within days.", r.Name, n(g))
		case g > 0:
			j.say(r, "errors", Weeks, false, "The disk %s made %s errors in the last 7 days that the pool had to repair: check its cable and watch it.", r.Name, n(g))
		}
	}
}

func (j *judge) link(r Reading) {
	switch r.Metric {
	case "errors":
		errs := j.growth(r, recent)
		p, ok := j.other(r, "packets")
		if !ok || errs < 100 {
			return
		}
		if packets := j.growth(p, recent); packets > 0 && errs/packets > 1e-5 {
			j.say(r, "errors", Weeks, false, "The network link %s received %s damaged packets in the last 24 hours: the cable, the transceiver or the switch port is probably bad.", r.Name, n(errs))
		}
	case "drops":
		if g := j.growth(r, recent); g >= 3 {
			j.say(r, "drops", Days, false, "The network link %s went down %s times in the last 24 hours: check the cable, the transceiver and the switch port.", r.Name, n(g))
		}
	}
}
