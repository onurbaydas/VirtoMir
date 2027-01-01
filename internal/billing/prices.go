package billing

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// PriceVersion holds from a day (UTC) until the next version begins.
type PriceVersion struct {
	From   string         `json:"from"` // 2026-12-01
	Prices map[string]Dec `json:"prices"`
}

// PriceList is what things cost, in one currency.
type PriceList struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Currency string         `json:"currency"`
	Versions []PriceVersion `json:"versions"`
}

const day = "2006-01-02"

// Tidy checks a price list and sorts its versions.
func (l PriceList) Tidy() (PriceList, error) {
	l.Name = strings.TrimSpace(l.Name)
	if err := text("name", l.Name, 1, 80); err != nil {
		return l, err
	}
	if _, ok := Digits(l.Currency); !ok {
		return l, invalidf("choose the currency from the list")
	}
	if len(l.Versions) == 0 {
		return l, invalidf("give at least one set of prices")
	}
	l.Versions = slices.Clone(l.Versions)
	for _, v := range l.Versions {
		if _, err := time.Parse(day, v.From); err != nil {
			return l, invalidf("%q is not a day like 2026-12-01", v.From)
		}
		for k, p := range v.Prices {
			if !slices.Contains(Metrics, k) {
				return l, invalidf("nothing is metered as %q", k)
			}
			if p < 0 {
				return l, invalidf("a price cannot be negative")
			}
		}
	}
	slices.SortFunc(l.Versions, func(a, b PriceVersion) int { return strings.Compare(a.From, b.From) })
	for i := 1; i < len(l.Versions); i++ {
		if l.Versions[i].From == l.Versions[i-1].From {
			return l, invalidf("two sets of prices begin on %s", l.Versions[i].From)
		}
	}
	return l, nil
}

// at is the version that holds at t; -1: none yet.
func (l PriceList) at(t time.Time) int {
	d := t.UTC().Format(day)
	for i := len(l.Versions) - 1; i >= 0; i-- {
		if l.Versions[i].From <= d {
			return i
		}
	}
	return -1
}

// Line of an invoice: one thing in one project at one price.
type Line struct {
	Project string `json:"project,omitempty"`
	Metric  string `json:"metric"`
	Unit    string `json:"unit"`
	// From is the day the price began, when it changed within the month.
	From string `json:"from,omitempty"`
	// Quantity is rounded for people. Metered and Per are exact: the amount is
	// Metered/Per × Price, rounded once.
	Quantity string `json:"quantity"`
	Metered  int64  `json:"metered"`
	Per      int64  `json:"per"`
	Price    Dec    `json:"price"`
	Amount   Minor  `json:"amount"`
}

// Charge prices rows of a month. A metric without a price costs nothing and gets no line. An
// hour before the first prices is an error: what it costs is not known.
func (l PriceList) Charge(mo Month, rows []Row, fee bool) ([]Line, Minor, error) {
	type key struct {
		project, metric string
		version         int
	}
	sums := map[key]int64{}
	for _, r := range rows {
		v := l.at(r.Hour)
		if v < 0 {
			return nil, 0, invalidf("the price list %s has no prices for %s; add a set that begins on or before that day", l.Name, r.Hour.UTC().Format(day))
		}
		for _, m := range Metrics {
			if q := r.of(m); q != 0 {
				sums[key{r.Project, m, v}] += q
			}
		}
	}
	if v := max(0, l.at(mo.Start())); fee && l.Versions[v].Prices[Fee] != 0 {
		sums[key{"", Fee, v}] = 1
	}
	lines, total := []Line{}, Minor(0)
	for k, q := range sums {
		price := l.Versions[k.version].Prices[k.metric]
		if price == 0 {
			continue
		}
		per := unit(k.metric, mo)
		a, err := cost(price, q, per, l.Currency)
		if err != nil {
			return nil, 0, err
		}
		if total, err = add(total, a); err != nil {
			return nil, 0, err
		}
		line := Line{Project: k.project, Metric: k.metric, Unit: Units[k.metric], Quantity: amount(q, per), Metered: q, Per: per, Price: price, Amount: a}
		if from := l.Versions[k.version].From; from > mo.Start().Format(day) || k.version+1 < len(l.Versions) && l.Versions[k.version+1].From < mo.End().Format(day) {
			line.From = max(from, mo.Start().Format(day))
		}
		lines = append(lines, line)
	}
	slices.SortFunc(lines, func(a, b Line) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), cmp.Compare(slices.Index(Metrics, a.Metric), slices.Index(Metrics, b.Metric)), strings.Compare(a.From, b.From))
	})
	return lines, total, nil
}

// Shape is a machine whose price is asked for.
type Shape struct {
	VCPUs     int   `json:"vcpus"`
	MemoryMiB int64 `json:"memoryMiB"`
	DiskGiB   int64 `json:"diskGiB"`
	GPUs      int   `json:"gpus,omitempty"`
	Addresses int   `json:"addresses,omitempty"`
}

// Monthly is what a machine that always runs costs in the month of t, without traffic and tax.
func (l PriceList) Monthly(s Shape, t time.Time) (Minor, error) {
	mo := MonthOf(t)
	sec := int64(mo.Hours()) * 3600
	v := l.at(t)
	if v < 0 {
		return 0, invalidf("the price list %s has no prices for today", l.Name)
	}
	now := l
	now.Versions = []PriceVersion{{From: "2000-01-01", Prices: l.Versions[v].Prices}}
	_, total, err := now.Charge(mo, []Row{{Hour: mo.Start(), Used: Used{CPU: int64(s.VCPUs) * sec, Memory: s.MemoryMiB * sec, Disk: s.DiskGiB << 10 * sec, GPU: int64(s.GPUs) * sec, Address: int64(s.Addresses) * sec}}}, false)
	return total, err
}
