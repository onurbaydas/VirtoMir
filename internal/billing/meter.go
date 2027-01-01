package billing

import (
	"bufio"
	"bytes"
	"cmp"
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

// Metrics that have a price.
const (
	CPU     = "cpu"        // while it runs
	Memory  = "memory"     // while it runs
	Disk    = "disk"       // provisioned, running or not
	Backups = "backup"     // what its backups take
	Out     = "trafficOut" // sent by the machine
	In      = "trafficIn"
	GPU     = "gpu"     // while the machine has it, running or not: nobody else can
	Address = "address" // public addresses
	Fee     = "fee"     // a fixed amount per customer and month
)

// Metrics in the order invoices list them.
var Metrics = []string{CPU, Memory, Disk, Backups, Out, In, GPU, Address, Fee}

// Units say what a price is for.
var Units = map[string]string{CPU: "vCPU hour", Memory: "GiB hour", Disk: "GiB month", Backups: "GiB month", Out: "GiB", In: "GiB", GPU: "GPU hour", Address: "address month", Fee: "month"}

// unit is how much of a metered quantity one priced unit is. A month is as long as that month.
func unit(metric string, m Month) int64 {
	month := int64(m.Hours()) * 3600
	switch metric {
	case CPU, GPU:
		return 3600
	case Memory:
		return 1024 * 3600
	case Disk, Backups:
		return 1024 * month
	case Address:
		return month
	case In, Out:
		return 1 << 30
	}
	return 1
}

// Month is "2026-12"; months, days and hours are those of UTC.
type Month string

// ParseMonth checks one.
func ParseMonth(s string) (Month, error) {
	t, err := time.Parse("2006-01", s)
	if err != nil || t.Year() < 2000 || t.Year() > 2999 {
		return "", invalidf("%q is not a month like 2026-12", s)
	}
	return Month(s), nil
}

// MonthOf a time.
func MonthOf(t time.Time) Month { return Month(t.UTC().Format("2006-01")) }

// Start of the month.
func (m Month) Start() time.Time { t, _ := time.Parse("2006-01", string(m)); return t }

// End is the start of the next one.
func (m Month) End() time.Time { return m.Start().AddDate(0, 1, 0) }

// Hours it has.
func (m Month) Hours() int { return int(m.End().Sub(m.Start()) / time.Hour) }

// Used is what was measured: seconds times CPUs, MiB, GPUs or addresses, and bytes.
type Used struct {
	CPU     int64 `json:"cpu,omitempty"`
	Memory  int64 `json:"memory,omitempty"`
	Disk    int64 `json:"disk,omitempty"`
	Backup  int64 `json:"backup,omitempty"`
	Out     int64 `json:"out,omitempty"`
	In      int64 `json:"in,omitempty"`
	GPU     int64 `json:"gpu,omitempty"`
	Address int64 `json:"address,omitempty"`
}

func (u Used) of(metric string) int64 {
	switch metric {
	case CPU:
		return u.CPU
	case Memory:
		return u.Memory
	case Disk:
		return u.Disk
	case Backups:
		return u.Backup
	case Out:
		return u.Out
	case In:
		return u.In
	case GPU:
		return u.GPU
	case Address:
		return u.Address
	}
	return 0
}

func (u *Used) add(o Used) {
	u.CPU += o.CPU
	u.Memory += o.Memory
	u.Disk += o.Disk
	u.Backup += o.Backup
	u.Out += o.Out
	u.In += o.In
	u.GPU += o.GPU
	u.Address += o.Address
}

// Row is one machine in one hour. Seconds is how much of the hour was watched: time in which
// VirtoMir did not run is not guessed and not charged.
type Row struct {
	Hour    time.Time `json:"hour"`
	Project string    `json:"project"`
	Machine string    `json:"machine"`
	Name    string    `json:"name"`
	Seconds int64     `json:"seconds"`
	Used
}

type rowKey struct {
	hour             int64
	project, machine string
}

func (r Row) key() rowKey { return rowKey{r.Hour.Unix(), r.Project, r.Machine} }

// Sample is a machine as it is now. Sent and Received count since it started.
type Sample struct {
	Machine, Name, Project     string
	Running                    bool
	VCPUs, GPUs, Addresses     int
	MemoryMiB, DiskMiB, Backup int64 // Backup in MiB
	Sent, Received             uint64
	Traffic                    bool // Sent and Received are known
}

// maxGap is the longest time between two looks that still counts as watched.
const maxGap = 3 * time.Minute

type counter struct {
	Out uint64 `json:"out"`
	In  uint64 `json:"in"`
}

type meterState struct {
	Last     time.Time          `json:"last"`
	Rows     []Row              `json:"rows"` // of hours that are not over
	Counters map[string]counter `json:"counters"`
	// Known: names and projects of machines, for the backups of those that are deleted.
	Known map[string]Known `json:"known"`
}

// Known is what is remembered about a machine.
type Known struct {
	Name    string `json:"name"`
	Project string `json:"project"`
}

// Meter keeps one file of finished hours per month in a folder, and the running hour next to
// them.
type Meter struct {
	dir   string
	mu    sync.Mutex
	st    meterState
	cache map[Month]cached
}

type cached struct {
	size int64
	rows []Row
}

// OpenMeter reads what was measured so far.
func OpenMeter(dir string) (*Meter, error) {
	m := &Meter{dir: dir, cache: map[Month]cached{}}
	err := os.MkdirAll(dir, 0o750)
	if err == nil {
		var raw []byte
		if raw, err = os.ReadFile(m.now()); errors.Is(err, fs.ErrNotExist) {
			err = nil
		} else if err == nil {
			if jerr := json.Unmarshal(raw, &m.st); jerr != nil {
				m.st, err = meterState{}, atomicfile.Quarantine(m.now(), jerr)
			}
		}
	}
	if m.st.Counters == nil {
		m.st.Counters = map[string]counter{}
	}
	if m.st.Known == nil {
		m.st.Known = map[string]Known{}
	}
	return m, err
}

func (m *Meter) now() string          { return filepath.Join(m.dir, "now.json") }
func (m *Meter) file(mo Month) string { return filepath.Join(m.dir, string(mo)+".jsonl") }
func hourOf(t time.Time) time.Time    { return t.UTC().Truncate(time.Hour) }
func since(prev, now uint64) (d int64) {
	if now < prev { // it started again
		prev = 0
	}
	if d = int64(now - prev); d < 0 {
		return 0
	}
	return d
}

// Known tells the last name and project of a machine that may be gone.
func (m *Meter) Known(machine string) (Known, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.st.Known[machine]
	return k, ok
}

// Tick counts the time since the last one for the machines there are now.
func (m *Meter) Tick(now time.Time, samples []Sample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now = now.UTC().Truncate(time.Second)
	from := m.st.Last
	if from.IsZero() || now.Before(from) || now.Sub(from) > maxGap {
		from = now
	}
	at := map[rowKey]int{}
	for i, r := range m.st.Rows {
		at[r.key()] = i
	}
	put := func(hour time.Time, s Sample, sec int64, u Used) {
		if u == (Used{}) && sec == 0 {
			return
		}
		r := Row{Hour: hour, Project: s.Project, Machine: s.Machine, Name: s.Name}
		i, ok := at[r.key()]
		if !ok {
			i = len(m.st.Rows)
			at[r.key()] = i
			m.st.Rows = append(m.st.Rows, r)
		}
		m.st.Rows[i].Name = s.Name
		m.st.Rows[i].Seconds += sec
		m.st.Rows[i].add(u)
	}
	seen := make(map[string]counter, len(samples))
	for _, s := range samples {
		for t := from; t.Before(now); {
			next := hourOf(t).Add(time.Hour)
			if next.After(now) {
				next = now
			}
			sec := int64(next.Sub(t) / time.Second)
			u := Used{Disk: s.DiskMiB * sec, Backup: s.Backup * sec, GPU: int64(s.GPUs) * sec, Address: int64(s.Addresses) * sec}
			if s.Running {
				u.CPU, u.Memory = int64(s.VCPUs)*sec, s.MemoryMiB*sec
			}
			put(hourOf(t), s, sec, u)
			t = next
		}
		if s.Traffic {
			if c, ok := m.st.Counters[s.Machine]; ok {
				put(hourOf(now), s, 0, Used{Out: since(c.Out, s.Sent), In: since(c.In, s.Received)})
			}
			seen[s.Machine] = counter{Out: s.Sent, In: s.Received}
		}
		if k := (Known{Name: s.Name, Project: s.Project}); m.st.Known[s.Machine] != k {
			m.st.Known[s.Machine] = k
		}
	}
	m.st.Counters, m.st.Last = seen, now
	return m.keep(hourOf(now))
}

// keep writes the hours before now to their months, then the rest. An hour that is written twice
// because the power went away in between counts once: rows reads the last one.
func (m *Meter) keep(now time.Time) error {
	done := map[Month][]Row{}
	open := []Row{}
	for _, r := range m.st.Rows {
		if r.Hour.Before(now) {
			done[MonthOf(r.Hour)] = append(done[MonthOf(r.Hour)], r)
		} else {
			open = append(open, r)
		}
	}
	for mo, rows := range done {
		if err := appendRows(m.file(mo), rows); err != nil {
			return err
		}
	}
	m.st.Rows = open
	raw, err := json.Marshal(m.st)
	if err != nil {
		return err
	}
	return atomicfile.Write(m.now(), raw, 0o600)
}

func appendRows(path string, rows []Row) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	var b bytes.Buffer
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			b.WriteByte('\n') // a line that was cut off stays alone
		}
	}
	enc := json.NewEncoder(&b)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	if _, err := f.Write(b.Bytes()); err != nil {
		return err
	}
	return f.Sync()
}

// Rows of a month, the running hour included, by hour and machine.
func (m *Meter) Rows(mo Month) ([]Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows, err := m.finished(mo)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(rows)
	for _, r := range m.st.Rows {
		if MonthOf(r.Hour) == mo {
			out = append(out, r)
		}
	}
	return tidy(out), nil
}

func tidy(rows []Row) []Row {
	at := make(map[rowKey]int, len(rows))
	out := rows[:0:0]
	for _, r := range rows {
		if i, ok := at[r.key()]; ok {
			out[i] = r
			continue
		}
		at[r.key()] = len(out)
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b Row) int {
		return cmp.Or(a.Hour.Compare(b.Hour), strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name), strings.Compare(a.Machine, b.Machine))
	})
	return out
}

func (m *Meter) finished(mo Month) ([]Row, error) {
	f, err := os.Open(m.file(mo))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if c, ok := m.cache[mo]; ok && c.size == st.Size() {
		return c.rows, nil
	}
	var rows []Row
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r Row
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Machine != "" {
			rows = append(rows, r)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	rows = tidy(rows)
	if len(m.cache) > 2 {
		clear(m.cache)
	}
	m.cache[mo] = cached{st.Size(), rows}
	return rows, nil
}

// Total is a machine over a month.
type Total struct {
	Project string `json:"project"`
	Machine string `json:"machine"`
	Name    string `json:"name"`
	Seconds int64  `json:"seconds"`
	Used
}

// Totals adds rows up per project and machine.
func Totals(rows []Row) []Total {
	at := map[[2]string]int{}
	out := []Total{}
	for _, r := range rows {
		k := [2]string{r.Project, r.Machine}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, Total{Project: r.Project, Machine: r.Machine})
		}
		out[i].Name = r.Name
		out[i].Seconds += r.Seconds
		out[i].add(r.Used)
	}
	slices.SortFunc(out, func(a, b Total) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name), strings.Compare(a.Machine, b.Machine))
	})
	return out
}
