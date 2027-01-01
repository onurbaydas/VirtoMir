package flows

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
)

const (
	// maxFlows a day; what comes after is folded: first the address outside, then the port.
	maxFlows = 4000
	dayForm  = "2006-01-02"
	// DefaultKeepDays is how long flows are kept.
	DefaultKeepDays = 28
)

type day struct {
	flows map[flowKey]*Flow
	names map[string]string // machines by ID, for those deleted since
	dirty bool
}

type dayFile struct {
	Names map[string]string `json:"names"`
	Flows []Flow            `json:"flows"`
}

// Store keeps the flows of some weeks, one file a day.
type Store struct {
	dir  string // "" keeps them in memory only
	mu   sync.RWMutex
	days map[string]*day
}

// OpenStore loads the days kept in dir. A file that cannot be read is moved aside.
func OpenStore(dir string) (*Store, error) {
	s := &Store{dir: dir, days: map[string]*day{}}
	if dir == "" {
		return s, nil
	}
	files, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil // made when there is something to keep
	}
	if err != nil {
		return s, err
	}
	var bad error
	for _, e := range files {
		name, ok := strings.CutSuffix(strings.TrimPrefix(e.Name(), "flows-"), ".json")
		if _, err := time.Parse(dayForm, name); !ok || err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			bad = errors.Join(bad, err)
			continue
		}
		var f dayFile
		if err := json.Unmarshal(b, &f); err != nil {
			bad = errors.Join(bad, atomicfile.Quarantine(p, err))
			continue
		}
		d := &day{flows: make(map[flowKey]*Flow, len(f.Flows)), names: f.Names}
		if d.names == nil {
			d.names = map[string]string{}
		}
		for _, x := range f.Flows {
			d.flows[x.key()] = &x
		}
		s.days[name] = d
	}
	return s, bad
}

// write makes the folder when it is not there yet, but never the state folder above it: that one
// missing means that its disk is.
func write(p string, b []byte) error {
	if err := os.Mkdir(filepath.Dir(p), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return atomicfile.Write(p, b, 0o600)
}

// Add folds flows into the day they were last seen on.
func (s *Store) Add(fs []Flow, names map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range fs {
		k := f.Last.UTC().Format(dayForm)
		d := s.days[k]
		if d == nil {
			d = &day{flows: map[flowKey]*Flow{}, names: map[string]string{}}
			s.days[k] = d
		}
		if d.flows[f.key()] == nil && len(d.flows) >= maxFlows {
			f = fold(f)
		}
		if d.flows[f.key()] == nil && len(d.flows) >= maxFlows {
			f.Port = 0
		}
		if old := d.flows[f.key()]; old != nil {
			old.add(f)
		} else {
			d.flows[f.key()] = &f
		}
		for _, p := range []string{f.From, f.To} {
			if id, ok := machineOf(p); ok && names[id] != "" {
				d.names[id] = names[id]
			}
		}
		d.dirty = true
	}
}

func fold(f Flow) Flow {
	if _, ok := addressOf(f.From); ok {
		f.From = partyOutside
	}
	if _, ok := addressOf(f.To); ok {
		f.To = partyOutside
	}
	return f
}

// Between sums up the flows of the days since from, the busiest first, with the names of the
// machines in them.
func (s *Store) Between(from time.Time) ([]Flow, map[string]string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	first := from.UTC().Format(dayForm)
	sum, names := map[flowKey]*Flow{}, map[string]string{}
	keys := make([]string, 0, len(s.days))
	for k := range s.days {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if k < first {
			continue
		}
		d := s.days[k]
		for id, n := range d.names {
			names[id] = n
		}
		for key, f := range d.flows {
			if f.Last.Before(from) {
				continue
			}
			if old := sum[key]; old != nil {
				old.add(*f)
			} else {
				c := *f
				sum[key] = &c
			}
		}
	}
	out := make([]Flow, 0, len(sum))
	for _, f := range sum {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b Flow) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(b.Conns, a.Conns), strings.Compare(a.From, b.From), strings.Compare(a.To, b.To),
			cmp.Compare(a.Port, b.Port), strings.Compare(a.Protocol, b.Protocol))
	})
	return out, names
}

// Since is the first day there is something of.
func (s *Store) Since() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var first time.Time
	for _, d := range s.days {
		for _, f := range d.flows {
			if first.IsZero() || f.First.Before(first) {
				first = f.First
			}
		}
	}
	return first
}

// Save writes the days that changed and deletes those older than keep days.
func (s *Store) Save(now time.Time, keep int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if keep <= 0 {
		keep = DefaultKeepDays
	}
	oldest := now.UTC().AddDate(0, 0, -keep).Format(dayForm)
	var errs error
	for k, d := range s.days {
		p := filepath.Join(s.dir, "flows-"+k+".json")
		if k < oldest {
			delete(s.days, k)
			if s.dir != "" {
				if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					errs = errors.Join(errs, err)
				}
			}
			continue
		}
		if !d.dirty || s.dir == "" {
			continue
		}
		f := dayFile{Names: d.names, Flows: make([]Flow, 0, len(d.flows))}
		for _, x := range d.flows {
			f.Flows = append(f.Flows, *x)
		}
		b, err := json.Marshal(f)
		if err == nil {
			err = write(p, b)
		}
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		d.dirty = false
	}
	return errs
}

// ---- From connections to flows ----------------------------------------------------------------

// Book knows whose address is whose.
type Book struct {
	owner map[netip.Addr]string // party; "" when two machines use it
	host  map[netip.Addr]bool
	names map[string]string
}

// NewBook writes down the machines' addresses and the host's own.
func NewBook(ms []Machine, host []netip.Addr) Book {
	b := Book{owner: map[netip.Addr]string{}, host: map[netip.Addr]bool{}, names: map[string]string{}}
	for _, a := range host {
		b.host[a.Unmap().WithZone("")] = true
	}
	for _, m := range ms {
		b.names[m.ID] = m.Name
		for _, a := range m.Addresses() {
			if p, taken := b.owner[a]; taken && p != MachineParty(m.ID) {
				b.owner[a] = ""
			} else {
				b.owner[a] = MachineParty(m.ID)
			}
		}
	}
	return b
}

// Party tells who has an address; "" when it cannot be told or does not matter.
func (b Book) Party(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	if p, ok := b.owner[a]; ok {
		return p
	}
	switch {
	case b.host[a]:
		return partyHost
	case !a.IsValid() || a.IsMulticast() || a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return ""
	}
	return AddressParty(a)
}

type connKey struct {
	protocol string
	from, to netip.AddrPort
}

type connState struct {
	bytes    uint64
	answered bool
	seen     time.Time
}

// Folder turns looks at the connection table into flows: a connection counts once, however
// often it is seen, and its bytes count as they grow.
type Folder struct {
	conns map[connKey]connState
}

// forget connections not seen for this long: the same ports are a new connection then.
const forget = 5 * time.Minute

// Fold adds what is new in cs since the last look.
func (f *Folder) Fold(now time.Time, cs []Conn, book Book) []Flow {
	first := f.conns == nil
	if first {
		f.conns = map[connKey]connState{}
	}
	sum := map[flowKey]*Flow{}
	for _, c := range cs {
		to := c.target()
		from, target := book.Party(c.From.Addr()), book.Party(to.Addr())
		_, m1 := machineOf(from)
		_, m2 := machineOf(target)
		if from == "" || target == "" || !m1 && !m2 || from == target {
			continue
		}
		port := int(to.Port())
		if c.Protocol == "udp" && (port == 67 || port == 68) {
			continue // DHCP
		}
		k := connKey{c.Protocol, c.From, to}
		old, known := f.conns[k]
		if c.Bytes == 0 {
			c.Bytes = old.bytes // seen by tcpdump as well, which counts nothing
		}
		d := Flow{From: from, To: target, Protocol: c.Protocol, Port: port, First: now.UTC(), Last: now.UTC()}
		switch {
		case !known:
			d.Conns = 1
			if !first { // what it sent before VirtoMir started was counted by the run before
				d.Bytes = int64(c.Bytes)
			}
			d.Unanswered = int64(index(!c.Answered))
		case c.Bytes >= old.bytes:
			d.Bytes = int64(c.Bytes - old.bytes)
		default: // the same ports again
			d.Conns, d.Bytes = 1, int64(c.Bytes)
		}
		answered := c.Answered || old.answered
		if known && !old.answered && answered {
			d.Unanswered = -1
		}
		f.conns[k] = connState{c.Bytes, answered, now}
		if s := sum[d.key()]; s != nil {
			// Unanswered may go down again: add clamps, so sum by hand.
			s.Conns, s.Bytes, s.Unanswered = s.Conns+d.Conns, s.Bytes+d.Bytes, s.Unanswered+d.Unanswered
		} else {
			sum[d.key()] = &d
		}
	}
	for k, c := range f.conns {
		if now.Sub(c.seen) > forget {
			delete(f.conns, k)
		}
	}
	out := make([]Flow, 0, len(sum))
	for _, x := range sum {
		out = append(out, *x)
	}
	return out
}
