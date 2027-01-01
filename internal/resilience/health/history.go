package health

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// Point is a value at a time (Unix seconds).
type Point struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

const (
	hourly = 72 * time.Hour       // one point an hour for three days
	daily  = 200 * 24 * time.Hour // then one a day for half a year
	gone   = 30 * 24 * time.Hour  // a part not seen for a month is forgotten
	hour   = int64(3600)
	day    = 24 * hour
	week   = 7 * 24 * time.Hour
	month  = 30 * 24 * time.Hour
	recent = 24 * time.Hour
)

// Series is one number over time, oldest first.
type Series []Point

// add appends p and thins out what is old: the last value of an hour, later of a day, stays.
func (s Series) add(p Point) Series {
	if n := len(s); n > 0 && s[n-1].T >= p.T {
		return s // the clock went back; keep the order
	}
	s = append(s, p)
	out := s[:0:0]
	for i, x := range s {
		age := time.Duration(p.T-x.T) * time.Second
		if age > daily {
			continue
		}
		step := hour
		if age > hourly {
			step = day
		}
		if i+1 < len(s) && s[i+1].T/step == x.T/step {
			continue
		}
		out = append(out, x)
	}
	return out
}

// since is the part of the series from t on, with the last point before it as the start.
func (s Series) since(t time.Time) Series {
	i := slices.IndexFunc(s, func(p Point) bool { return p.T >= t.Unix() })
	if i < 0 {
		return nil
	}
	return s[max(i-1, 0):]
}

// Growth is how much a counter grew since t. A counter that starts again (reboot) counts
// from zero.
func (s Series) Growth(t time.Time) float64 {
	sum := 0.0
	part := s.since(t)
	for i := 1; i < len(part); i++ {
		switch d := part[i].V - part[i-1].V; {
		case d >= 0:
			sum += d
		default:
			sum += part[i].V
		}
	}
	return sum
}

// span is how long the series reaches back from its newest point.
func (s Series) span() time.Duration {
	if len(s) < 2 {
		return 0
	}
	return time.Duration(s[len(s)-1].T-s[0].T) * time.Second
}

// mean of the points between from and to; ok is false with fewer than min of them.
func (s Series) mean(from, to time.Time, min int) (v float64, ok bool) {
	n := 0
	for _, p := range s {
		if p.T >= from.Unix() && p.T < to.Unix() {
			v += p.V
			n++
		}
	}
	if n < min || n == 0 {
		return 0, false
	}
	return v / float64(n), true
}

// slope is the change per day over the whole series (least squares).
func (s Series) slope() float64 {
	n := float64(len(s))
	if n < 2 {
		return 0
	}
	var sx, sy, sxx, sxy float64
	for _, p := range s {
		x := float64(p.T-s[0].T) / float64(day)
		sx, sy, sxx, sxy = sx+x, sy+p.V, sxx+x*x, sxy+x*p.V
	}
	d := n*sxx - sx*sx
	if d == 0 {
		return 0
	}
	return (n*sxy - sx*sy) / d
}

// Store keeps the series, the newest look and what was found, in one file of -state-dir.
type Store struct {
	path string
	mu   sync.Mutex
	data stored
}

type stored struct {
	Series   map[string]Series `json:"series"`
	Last     Look              `json:"last"`
	Findings []Finding         `json:"findings"`
}

// Open loads path ("" keeps everything in memory). A file that cannot be read is moved aside
// and reported; the store works, with an empty history.
func Open(path string) (*Store, error) {
	s := &Store{path: path, data: stored{Series: map[string]Series{}}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		s.data = stored{Series: map[string]Series{}}
		return s, atomicfile.Quarantine(path, err)
	}
	if s.data.Series == nil {
		s.data.Series = map[string]Series{}
	}
	return s, nil
}

// Add records a look, judges it and returns the findings that were not there before.
func (s *Store) Add(l Look) (all, fresh []Finding, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range l.Readings {
		k := r.Key()
		s.data.Series[k] = s.data.Series[k].add(Point{T: l.At.Unix(), V: r.Value})
	}
	for k, x := range s.data.Series {
		if len(x) == 0 || l.At.Sub(time.Unix(x[len(x)-1].T, 0)) > gone {
			delete(s.data.Series, k)
		}
	}
	before := map[string]Finding{}
	for _, f := range s.data.Findings {
		before[f.ID] = f
	}
	all = Judge(l, s.data.Series)
	for i := range all {
		old, was := before[all[i].ID]
		if was {
			all[i].Since = old.Since
		}
		if !was || rank(all[i].Urgency) < rank(old.Urgency) { // new, or more urgent than it was
			fresh = append(fresh, all[i])
		}
	}
	s.data.Last, s.data.Findings = l, all
	if s.path != "" {
		raw, merr := json.Marshal(s.data)
		if merr != nil {
			return all, fresh, merr
		}
		err = atomicfile.Write(s.path, raw, 0o600)
	}
	return slices.Clone(all), fresh, err
}

// State is the newest look with what was found in it.
func (s *Store) State() (Look, []Finding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Last, slices.Clone(s.data.Findings)
}

// History is the series of one reading.
func (s *Store) History(key string) Series {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.data.Series[key])
}
