package hypervisors

// The other hosts' measurements: read every half minute, kept as history, and handed to the
// alerts.

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/history"
	"github.com/onurbaydas/virtomir/internal/imports"
)

const watchEvery = 30 * time.Second

type watcher struct {
	mu   sync.Mutex
	last map[string]counters // hypervisor/machine → the reading before
	rate map[string]Usage    // and the rates of the newest
	seen map[string]Seen
	busy map[string]bool // a look that has not come back
	hist *history.Store
}

// Seen is a host as the last look found it. When it does not answer, the machines are the ones
// it had before.
type Seen struct {
	Info     Info
	At       time.Time // when it last answered
	Machines []Machine
	Nodes    []Node
	Stores   []Datastore
	Error    string
	tried    time.Time // of Error
}

func (w *watcher) open(stateDir string, log *slog.Logger) {
	w.last, w.rate, w.seen = map[string]counters{}, map[string]Usage{}, map[string]Seen{}
	w.busy = map[string]bool{}
	if stateDir == "" {
		w.hist = history.New()
		return
	}
	var err error
	if w.hist, err = history.Open(filepath.Join(stateDir, "hypervisors-history.gob")); err != nil {
		log.Warn("the history of other hosts starts anew", "err", err)
		if w.hist == nil {
			w.hist = history.New()
		}
	}
}

func (w *watcher) forget(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.seen, id)
	for k := range w.last {
		if strings.HasPrefix(k, id+"/") {
			delete(w.last, k)
			delete(w.rate, k)
		}
	}
}

func usageKey(m Machine) string { return m.Hypervisor + "/" + m.ID }

// rates fills in what only two readings can tell. Readings closer together than ten seconds
// use the earlier result, so that several open pages do not disturb each other.
func (w *watcher) rates(ms []Machine) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range ms {
		m := &ms[i]
		if m.Usage == nil || m.raw.at.IsZero() {
			continue
		}
		k := usageKey(*m)
		was, ok := w.last[k]
		sec := m.raw.at.Sub(was.at).Seconds()
		if !ok || sec >= 10 {
			if ok {
				per := func(now, then float64) float64 { return max(0, (now-then)/sec) } // a restart begins at 0 again
				w.rate[k] = Usage{CPUPercent: per(m.raw.cpu, was.cpu) * 100 / float64(max(1, m.VCPUs)), DiskRead: per(m.raw.diskRead, was.diskRead), DiskWrite: per(m.raw.diskWrite, was.diskWrite),
					NetIn: per(m.raw.netIn, was.netIn), NetOut: per(m.raw.netOut, was.netOut)}
			}
			w.last[k] = m.raw
		}
		r := w.rate[k]
		m.Usage.DiskRead, m.Usage.DiskWrite, m.Usage.NetIn, m.Usage.NetOut = r.DiskRead, r.DiskWrite, r.NetIn, r.NetOut
		if m.raw.cpu > 0 {
			m.Usage.CPUPercent = min(100, r.CPUPercent)
		}
	}
}

func (w *watcher) keep(name string, at time.Time, u *Usage) {
	if u == nil {
		return
	}
	for k, v := range map[string]float64{"cpu": u.CPUPercent, "mem": float64(u.MemoryUsedMiB), "rd": u.DiskRead, "wr": u.DiskWrite, "in": u.NetIn, "out": u.NetOut} {
		w.hist.Add(name+"|"+k, at, v)
	}
}

// watchRemotes looks at every added host until ctx ends.
func (m *Manager) watchRemotes(ctx context.Context) {
	defer func() { _ = m.watch.hist.Save() }()
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for n := 1; ; n++ {
		m.look(ctx)
		if n%20 == 0 {
			if err := m.watch.hist.Save(); err != nil {
				m.log.Warn("save the history of other hosts", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) look(ctx context.Context) {
	_, all := m.list()
	var wg sync.WaitGroup
	for id, h := range all {
		if !strings.Contains(id, "@") {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			w := &m.watch
			w.mu.Lock()
			stuck := w.busy[id]
			w.busy[id] = true
			w.mu.Unlock()
			if stuck {
				return
			}
			_, err := within(c, func() (bool, error) {
				defer func() {
					w.mu.Lock()
					delete(w.busy, id)
					w.mu.Unlock()
				}()
				m.lookAt(c, id, h)
				return true, nil
			})
			if err != nil && ctx.Err() == nil {
				w.mu.Lock()
				if s, ok := w.seen[id]; ok {
					s.Error, s.tried = err.Error(), time.Now()
					w.seen[id] = s
				}
				w.mu.Unlock()
			}
		})
	}
	wg.Wait()
}

// within is f's result, or an error when ctx ends first: a connection that hangs does not hold
// up the other hosts. f goes on alone then, until its connection is given up.
func within[T any](ctx context.Context, f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	done := make(chan answer, 1)
	go func() {
		v, err := f()
		done <- answer{v, err}
	}()
	select {
	case a := <-done:
		return a.v, a.err
	case <-ctx.Done():
		var none T
		return none, errors.New("it did not answer in time")
	}
}

// info is h.Info in time. A host that did not answer the last look is not asked by every page
// that is open: the next look tells when it is back.
func (m *Manager) info(ctx context.Context, id string, h Hypervisor) Info {
	r, added := m.Remote(id)
	if !added {
		return h.Info(ctx)
	}
	m.watch.mu.Lock()
	s := m.watch.seen[id]
	m.watch.mu.Unlock()
	in := Info{ID: id, Kind: r.Kind, Name: r.Name, Address: r.Address, State: "stopped", Version: s.Info.Version, Product: s.Info.Product, Message: s.Error, Cloud: imports.CloudName(r.Kind) != ""}
	if in.Cloud && in.Product == "" {
		in.Product = imports.CloudName(r.Kind)
	}
	if s.Error != "" && time.Since(s.tried) < 2*watchEvery {
		return in
	}
	got, err := within(ctx, func() (Info, error) { return h.Info(ctx), nil })
	if err != nil {
		in.Message = err.Error()
		return in
	}
	return got
}

func (m *Manager) lookAt(ctx context.Context, id string, h Hypervisor) {
	w := &m.watch
	w.mu.Lock()
	s := w.seen[id]
	w.mu.Unlock()
	s.Info, s.Error = h.Info(ctx), ""
	fail := func(why string) {
		if ctx.Err() == context.Canceled { //nolint:errorlint // the daemon stops
			return
		}
		s.Error, s.tried = why, time.Now()
		w.mu.Lock()
		w.seen[id] = s
		w.mu.Unlock()
	}
	if s.Info.State != "running" {
		fail(s.Info.Message)
		return
	}
	ms, err := h.Machines(ctx)
	if err != nil {
		fail(err.Error())
		return
	}
	w.rates(ms)
	now := time.Now()
	s.At, s.Machines = now, ms
	for _, x := range ms {
		w.keep(usageKey(x), now, x.Usage)
	}
	if i, ok := h.(Inventorier); ok {
		if inv, err := i.Inventory(ctx); err == nil {
			s.Nodes, s.Stores = inv.Nodes, inv.Stores
			for _, n := range inv.Nodes {
				w.keep(id+"|node|"+n.Name, now, n.Usage)
			}
		}
	}
	if _, err := m.Get(id); err != nil {
		return // removed meanwhile
	}
	w.mu.Lock()
	w.seen[id] = s
	w.mu.Unlock()
}

// Seen are the added hosts as the last look found them, in the order of their IDs.
func (m *Manager) Seen() []Seen {
	m.watch.mu.Lock()
	defer m.watch.mu.Unlock()
	out := make([]Seen, 0, len(m.watch.seen))
	for _, k := range sortedKeys(m.watch.seen) {
		out = append(out, m.watch.seen[k])
	}
	return out
}

// Before gives the machines a host had when it last answered.
func (m *Manager) Before(id string) ([]Machine, time.Time) {
	m.watch.mu.Lock()
	defer m.watch.mu.Unlock()
	s := m.watch.seen[id]
	out := slices.Clone(s.Machines)
	for i := range out {
		out[i].State, out[i].Usage = "unknown", nil
	}
	return out, s.At
}

// Metrics of the history.
var Metrics = []string{"cpu", "mem", "rd", "wr", "in", "out"}

// History of a machine, or of a node when machine is empty.
func (m *Manager) History(id, machine, node string, span time.Duration) (map[string]history.Result, error) {
	name := id + "/" + machine
	if machine == "" {
		name = id + "|node|" + node
	}
	out := map[string]history.Result{}
	for _, k := range Metrics {
		r, err := m.watch.hist.Query([]string{name + "|" + k}, span, time.Now())
		if err != nil {
			return nil, invalidf("%v", err)
		}
		out[k] = minutes(r)
	}
	return out, nil
}

// minutes makes one point a minute out of steps shorter than the time between two looks, which
// would leave most of them empty.
func minutes(r history.Result) history.Result {
	n := int(60 / max(1, r.Step))
	if n <= 1 {
		return r
	}
	for name, vals := range r.Series {
		var out []*float64
		for from := 0; from < len(vals); from += n {
			sum, count := 0.0, 0
			for _, v := range vals[from:min(from+n, len(vals))] {
				if v != nil {
					sum, count = sum+*v, count+1
				}
			}
			if count == 0 {
				out = append(out, nil)
				continue
			}
			sum /= float64(count)
			out = append(out, &sum)
		}
		r.Series[name] = out
	}
	r.Step *= int64(n)
	return r
}
