package energy

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

// Load is what the host did since the last step.
type Load struct {
	CPUPct   float64 // all CPUs = 100
	CPUs     int
	MemKiB   uint64
	Machines []MachineLoad // the running ones
}

// MachineLoad is one machine's part of it.
type MachineLoad struct {
	UUID, Name string
	Cores      float64 // host CPUs it kept busy
	MemKiB     uint64
}

// Day is the electricity of one day (local time), in watt hours.
type Day struct {
	Date string  `json:"date"` // 2027-01-31
	Wh   float64 `json:"wh"`
	// LowW and HighW are the least and the most it drew for a minute.
	LowW     float64            `json:"lowW"`
	HighW    float64            `json:"highW"`
	Minutes  float64            `json:"minutes"` // measured
	Sources  []string           `json:"sources"`
	Machines map[string]float64 `json:"machines"` // UUID -> Wh
}

type month struct {
	Days  []Day             `json:"days"`
	Names map[string]string `json:"names"` // machines that are gone keep their name
}

// Now is the last step.
type Now struct {
	Reading
	At       time.Time          `json:"at"`
	Machines map[string]float64 `json:"machines"` // UUID -> W
}

// maxStep: a longer gap (the host slept, VirtoMir was not running) was not measured.
const maxStep = 5 * time.Minute

// Meter adds readings up, one file per month in dir ("" keeps them in memory).
type Meter struct {
	dir string

	mu     sync.Mutex
	key    string // month in cur, 2027-01
	cur    month
	last   time.Time
	now    Now
	before []Day // the last days of the month before
	saved  time.Time
	unread error
}

// NewMeter counts into dir.
func NewMeter(dir string) *Meter { return &Meter{dir: dir} }

func (m *Meter) load(key string) (month, error) {
	mo := month{Names: map[string]string{}}
	if m.dir == "" {
		return mo, nil
	}
	path := filepath.Join(m.dir, "energy-"+key+".json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return mo, nil
	}
	if err != nil {
		return mo, err
	}
	if err := json.Unmarshal(raw, &mo); err != nil {
		return month{Names: map[string]string{}}, atomicfile.Quarantine(path, err)
	}
	if mo.Names == nil {
		mo.Names = map[string]string{}
	}
	return mo, nil
}

// Save writes the current month.
func (m *Meter) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveLocked()
}

func (m *Meter) saveLocked() error {
	if m.dir == "" || m.key == "" || m.unread != nil {
		return nil
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(m.cur)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(m.dir, "energy-"+m.key+".json"), raw, 0o600)
}

// Estimate is what a host draws at a load, between the two values an admin entered.
func (h HostWatts) Estimate(cpuPct float64) float64 {
	return h.Idle + (h.Full-h.Idle)*min(max(cpuPct, 0), 100)/100
}

// Step counts the time since the last one. Entered watts are used where no sensor covers the
// whole host.
func (m *Meter) Step(now time.Time, r Reading, known HostWatts, l Load) error {
	if !r.Whole() && known.Full > 0 {
		r = Reading{known.Estimate(l.CPUPct), FromEstimate}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	step := now.Sub(m.last)
	m.last = now
	if r.Source == "" {
		m.now = Now{At: now}
		return nil
	}
	err := m.turn(now)
	if m.unread != nil {
		return err
	}
	// The least it drew in the last days is what it draws with nothing to do.
	idle := r.Watts
	days := append(slices.Clone(m.before), m.cur.Days...)
	for _, d := range days[max(0, len(days)-7):] {
		if d.LowW > 0 && slices.Contains(d.Sources, r.Source) {
			idle = min(idle, d.LowW)
		}
	}
	if r.Source == FromEstimate {
		idle = known.Idle // entered: no need to wait for a quiet minute
	}
	watts := split(r.Watts, idle, l)
	m.now = Now{Reading: r, At: now, Machines: watts}
	if step <= 0 || step > maxStep {
		return err
	}
	d := m.day(now.Format(time.DateOnly))
	hours := step.Hours()
	d.Wh += r.Watts * hours
	d.Minutes += step.Minutes()
	if !slices.Contains(d.Sources, r.Source) {
		d.Sources = append(d.Sources, r.Source)
	}
	if d.Sources[0] == r.Source { // a BMC that misses a turn must not look like a quiet minute
		if d.LowW == 0 || r.Watts < d.LowW {
			d.LowW = r.Watts
		}
		d.HighW = max(d.HighW, r.Watts)
	}
	for _, x := range l.Machines {
		d.Machines[x.UUID] += watts[x.UUID] * hours
		m.cur.Names[x.UUID] = x.Name
	}
	if now.Sub(m.saved) >= 5*time.Minute {
		m.saved = now
		if serr := m.saveLocked(); serr != nil {
			return serr
		}
	}
	return err
}

// turn opens the month of now.
func (m *Meter) turn(now time.Time) error {
	key := now.Format("2006-01")
	if key == m.key {
		return nil
	}
	var err error
	if m.key != "" {
		err = m.saveLocked()
	}
	mo, lerr := m.load(key)
	if lerr != nil {
		err = lerr
		if _, serr := os.Stat(filepath.Join(m.dir, "energy-"+key+".json")); serr == nil {
			m.key, m.unread = "", lerr // it is still there: try again instead of writing over it
			return lerr
		}
	}
	m.key, m.cur, m.unread = key, mo, nil
	first := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, now.Location())
	prev, _ := m.load(first.AddDate(0, -1, 0).Format("2006-01"))
	m.before = prev.Days[max(0, len(prev.Days)-7):]
	return err
}

func (m *Meter) day(date string) *Day {
	for i := range m.cur.Days {
		if m.cur.Days[i].Date == date {
			return &m.cur.Days[i]
		}
	}
	m.cur.Days = append(m.cur.Days, Day{Date: date, Machines: map[string]float64{}})
	return &m.cur.Days[len(m.cur.Days)-1]
}

// split gives each machine its part of the watts. What the host draws with nothing to do goes
// by memory, what the load adds goes by CPU time. What is left over (free memory, work of
// the host itself) is the host's own.
func split(watts, idle float64, l Load) map[string]float64 {
	out := make(map[string]float64, len(l.Machines))
	busy := l.CPUPct / 100 * float64(l.CPUs)
	var cores float64
	var mem uint64
	for _, x := range l.Machines {
		cores += x.Cores
		mem += x.MemKiB
	}
	busy = max(busy, cores) // the two are sampled a moment apart
	total := max(l.MemKiB, mem)
	for _, x := range l.Machines {
		var w float64
		if total > 0 {
			w += idle * float64(x.MemKiB) / float64(total)
		}
		if busy > 0 {
			w += (watts - idle) * x.Cores / busy
		}
		out[x.UUID] = w
	}
	return out
}

// Current is the last step.
func (m *Meter) Current() Now {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.now
	n.Machines = make(map[string]float64, len(m.now.Machines))
	for k, v := range m.now.Machines {
		n.Machines[k] = v
	}
	return n
}

// Month is what was counted in a month (2027-01), and the names of its machines.
func (m *Meter) Month(key string) ([]Day, map[string]string, error) {
	if _, err := time.Parse("2006-01", key); err != nil {
		return nil, nil, errors.New("a month is written like 2027-01")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mo := m.cur
	if key != m.key {
		var err error
		if mo, err = m.load(key); err != nil {
			return nil, nil, err
		}
	}
	raw, err := json.Marshal(mo) // a copy
	if err != nil {
		return nil, nil, err
	}
	var out month
	err = json.Unmarshal(raw, &out)
	return out.Days, out.Names, err
}

// Months lists the months there are files of, newest first.
func (m *Meter) Months() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []string{}
	if m.key != "" {
		out = append(out, m.key)
	}
	files, _ := filepath.Glob(filepath.Join(m.dir, "energy-*.json"))
	for _, f := range files {
		k := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "energy-"), ".json")
		if _, err := time.Parse("2006-01", k); m.dir != "" && err == nil && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}
