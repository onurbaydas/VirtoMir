package instant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os/exec"
	"slices"
	"time"

	"github.com/onurbaydas/virtomir/internal/nbd"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Ransomware rewrites much of a disk at once, and what it writes looks like noise. Between two
// backups of a machine it shows as an unusual share of changed blocks, of which many could be
// read before and are noise now. Both are compared with the same machine's own past: a database
// host or a video archive changes a lot every day, a disk encrypted from inside is always noise.
// Reading a sample is enough and keeps it cheap. It is a hint, not a virus scanner.

// Verdicts.
const (
	First    = "first"    // nothing before it to compare with
	Learning = "learning" // not enough past yet
	Clean    = "clean"
	Suspect  = "suspicious"
	After    = "after" // made after a suspicious one that nobody has judged yet
)

const (
	senseBlock   = 64 << 10
	senseSamples = 512  // changed blocks looked at, for all disks
	probeBlocks  = 2048 // blocks compared when a full backup does not say what changed
	noise        = 7.95 // bits per byte; random data has 7.997
	readable     = 7.5
	minPast      = 5  // backups to learn from before anything is called suspicious
	minJudged    = 24 // changed blocks needed to say something about their content
	keepSenses   = 90
)

// Measure is a backup compared with the one before it.
type Measure struct {
	Backup   string    `json:"backup"`
	Created  time.Time `json:"created"`
	Previous string    `json:"previous,omitempty"`
	// Changed is the share of the machine's data that changed; Noise the share of the changed
	// blocks that look encrypted or compressed; Turned the share of those that could be read
	// before and look like that now.
	Changed float64 `json:"changed"`
	Noise   float64 `json:"noise"`
	Turned  float64 `json:"turned"`
	Samples int     `json:"samples"`
	Verdict string  `json:"verdict"`
	// UsualChanged and UsualTurned are the machine's own past, for the explanation.
	UsualChanged float64 `json:"usualChanged"`
	UsualTurned  float64 `json:"usualTurned"`
	Reason       string  `json:"reason,omitempty"`
	Fine         bool    `json:"fine,omitempty"` // a person said so
}

// History is one machine's, oldest first.
type History struct {
	Name     string    `json:"name"`
	Measures []Measure `json:"measures"`
	Held     string    `json:"held,omitempty"` // the last clean backup, kept from retention
}

// Sense is what is shown of a machine.
type Sense struct {
	UUID      string    `json:"uuid"`
	Name      string    `json:"name"`
	State     string    `json:"state"`     // learning, clean or suspicious
	Learned   int       `json:"learned"`   // backups to compare with
	Needed    int       `json:"needed"`    // and how many it takes
	LastClean string    `json:"lastClean"` // backup ID, when State is suspicious
	Measures  []Measure `json:"measures"`  // newest first
}

type backupFiles struct {
	Incremental bool // its own files hold exactly what changed since the one before
	Disks       map[string]string
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	v = slices.Sorted(slices.Values(v))
	if n := len(v); n%2 == 0 {
		return (v[n/2-1] + v[n/2]) / 2
	}
	return v[len(v)/2]
}

// judge compares m with the machine's past (oldest first) and fills in the verdict.
func judge(past []Measure, m Measure) Measure {
	var changed, turned, noisy []float64
	open := false
	for _, p := range past {
		if p.Verdict == Suspect && !p.Fine {
			open = true
		}
		if p.Verdict == First || (p.Verdict == Suspect || p.Verdict == After) && !p.Fine {
			continue // never learn from what may be an attack
		}
		changed = append(changed, p.Changed)
		if p.Samples >= minJudged {
			turned, noisy = append(turned, p.Turned), append(noisy, p.Noise)
		}
	}
	m.UsualChanged, m.UsualTurned = median(changed), median(turned)
	most := 0.0
	if len(changed) > 0 {
		most = slices.Max(changed)
	}
	usualNoise := median(noisy)
	switch {
	case open:
		m.Verdict = After
	case m.Previous == "":
		m.Verdict = First
	case len(changed) < minPast:
		m.Verdict = Learning
	case m.Samples < minJudged:
		m.Verdict = Clean
	case m.Turned >= max(0.3, 3*m.UsualTurned+0.1) && m.Changed >= max(0.01, 2*m.UsualChanged),
		m.Noise >= max(0.7, usualNoise+0.3) && m.Changed >= max(0.05, 4*most):
		m.Verdict = Suspect
		m.Reason = fmt.Sprintf("%.0f %% of its data changed since the backup before it (usually about %.1f %%), %.0f %% of what changed looks encrypted now, and %.0f %% of the overwritten data could be read before and cannot any more (usually %.0f %%).",
			m.Changed*100, m.UsualChanged*100, m.Noise*100, m.Turned*100, m.UsualTurned*100)
	default:
		m.Verdict = Clean
	}
	return m
}

func lastClean(h *History) string {
	clean := ""
	for _, m := range h.Measures {
		if m.Verdict == Suspect && !m.Fine {
			return clean
		}
		clean = m.Backup
	}
	return ""
}

// Senses is what is known about each machine's backups.
func (s *Service) Senses() []Sense {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Sense{}
	for uuid, h := range s.st.Senses {
		x := Sense{UUID: uuid, Name: h.Name, State: Learning, Needed: minPast, Measures: slices.Clone(h.Measures)}
		for _, m := range h.Measures {
			switch {
			case m.Verdict == Suspect && !m.Fine:
				x.State, x.LastClean = Suspect, lastClean(h)
			case m.Verdict != First && m.Verdict != After:
				x.Learned++
			}
		}
		if x.State == Learning && x.Learned >= minPast {
			x.State = Clean
		}
		slices.Reverse(x.Measures)
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b Sense) int {
		if (a.State == Suspect) != (b.State == Suspect) {
			if a.State == Suspect {
				return -1
			}
			return 1
		}
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	return out
}

// Fine is a person's word that a suspicious backup is all right: it counts as the machine's past
// from then on, and the backups after it are judged like any other.
func (s *Service) Fine(uuid, backup string) error {
	done, err := s.claim("sense")
	if err != nil {
		return err
	}
	defer done()
	found, held := false, ""
	err = s.change(func(st *state) {
		h := st.Senses[uuid]
		if h == nil {
			return
		}
		for i := range h.Measures {
			m := &h.Measures[i]
			if m.Backup == backup && m.Verdict == Suspect {
				m.Fine, found = true, true
			} else if found && m.Verdict == After {
				*m = judge(h.Measures[:i], *m)
			}
		}
		if found && lastClean(h) == "" {
			held, h.Held = h.Held, ""
		}
	})
	if !found {
		return fmt.Errorf("%w: no suspicious backup with this ID", ErrNotFound)
	}
	if held != "" {
		_ = s.o.Host.ReleaseBackup(s.dir(), held, "clean")
	}
	return err
}

// SenseNew compares the backups that came since the last time, oldest first.
func (s *Service) SenseNew(ctx context.Context) error {
	if s.Settings().SenseOff {
		return nil
	}
	done, err := s.claim("sense")
	if err != nil {
		return nil
	}
	defer done()
	all, err := s.o.Host.ListBackups(s.dir(), "")
	if err != nil {
		return err
	}
	slices.SortFunc(all, func(a, b virt.Backup) int { return a.Created.Compare(b.Created) })
	before := map[string]virt.Backup{}
	for _, b := range all {
		if b.Kind != "" || ctx.Err() != nil {
			continue
		}
		if slices.ContainsFunc(b.Disks, func(d virt.BackupDisk) bool { return d.KeyID != "" }) {
			continue // VirtoMir encrypted it: what is in it does not show in its blocks
		}
		prev, has := before[b.DomainUUID]
		before[b.DomainUUID] = b
		s.mu.Lock()
		h := s.st.Senses[b.DomainUUID]
		known := h != nil && (slices.ContainsFunc(h.Measures, func(m Measure) bool { return m.Backup == b.ID }) ||
			len(h.Measures) > 0 && !b.Created.After(h.Measures[len(h.Measures)-1].Created))
		s.mu.Unlock()
		if known {
			continue
		}
		m := Measure{}
		if has {
			if m, err = s.compare(ctx, prev, b); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				s.o.Log.Warn("a backup could not be compared", "backup", b.ID, "err", err)
				continue
			}
			m.Previous = prev.ID
		}
		m.Backup, m.Created = b.ID, b.Created
		s.add(b, m)
	}
	return ctx.Err()
}

func (s *Service) compare(ctx context.Context, prev, b virt.Backup) (Measure, error) {
	open := func(b virt.Backup) (backupFiles, error) {
		full, chains, err := s.o.Host.BackupChain(ctx, s.dir(), b.ID)
		f := backupFiles{Incremental: b.Incremental && b.Parent == prev.ID, Disks: map[string]string{}}
		for i, ch := range chains {
			f.Disks[full.Disks[i].Target] = ch[0]
		}
		return f, err
	}
	p, err := open(prev)
	if err != nil {
		return Measure{}, err
	}
	c, err := open(b)
	if err != nil {
		return Measure{}, err
	}
	return s.measure(ctx, p, c)
}

func (s *Service) add(b virt.Backup, m Measure) {
	hold := ""
	_ = s.change(func(st *state) {
		h := st.Senses[b.DomainUUID]
		if h == nil {
			h = &History{}
			st.Senses[b.DomainUUID] = h
		}
		h.Name = b.Domain
		m = judge(h.Measures, m)
		h.Measures = append(h.Measures, m)
		if m.Verdict == Suspect {
			hold = lastClean(h)
			h.Held = hold
		}
		// An unanswered suspicion stays whatever its age.
		for len(h.Measures) > keepSenses && (h.Measures[0].Verdict != Suspect || h.Measures[0].Fine) {
			h.Measures = h.Measures[1:]
		}
	})
	if m.Verdict != Suspect {
		return
	}
	if hold != "" {
		if err := s.o.Host.HoldBackup(s.dir(), hold, "clean", "it is the last clean backup before a suspicious one"); err != nil {
			s.o.Log.Warn("the last clean backup is not protected from retention", "backup", hold, "err", err)
		}
	}
	s.o.Log.Warn("a backup looks as if its machine had been encrypted", "backup", m.Backup, "reason", m.Reason)
	if s.o.OnSuspect != nil {
		s.o.OnSuspect(b.Domain, m.Reason)
	}
}

type span struct{ off, length int64 }

// ownExtents is what a qcow2 file holds itself, without the files below it.
func ownExtents(ctx context.Context, file string) ([]span, error) {
	out, err := exec.CommandContext(ctx, "qemu-img", "map", "--output=json", "-f", "qcow2", file).Output()
	if err != nil {
		return nil, fmt.Errorf("qemu-img map: %w", err)
	}
	var list []struct {
		Start  int64 `json:"start"`
		Length int64 `json:"length"`
		Depth  int   `json:"depth"`
		Zero   bool  `json:"zero"`
		Data   bool  `json:"data"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("qemu-img map: %w", err)
	}
	var spans []span
	for _, e := range list {
		if e.Depth == 0 && e.Data && !e.Zero {
			spans = append(spans, span{e.Start, e.Length})
		}
	}
	return spans, nil
}

// pick spreads at most n block positions evenly over the spans.
func pick(spans []span, n int) []int64 {
	var blocks int64
	for _, s := range spans {
		blocks += (s.length + senseBlock - 1) / senseBlock
	}
	take := min(int64(n), blocks)
	out := make([]int64, 0, take)
	var seen int64
	for _, s := range spans {
		k := (s.length + senseBlock - 1) / senseBlock
		for int64(len(out)) < take {
			want := int64(len(out)) * blocks / take
			if want >= seen+k {
				break
			}
			out = append(out, s.off+(want-seen)*senseBlock)
		}
		seen += k
	}
	return out
}

func entropy(b []byte) float64 {
	if len(b) == 0 {
		return 0
	}
	var n [256]int
	for _, x := range b {
		n[x]++
	}
	h := 0.0
	for _, c := range n {
		if c > 0 {
			p := float64(c) / float64(len(b))
			h -= p * math.Log2(p)
		}
	}
	return h
}

func empty(b []byte) bool { return !slices.ContainsFunc(b, func(x byte) bool { return x != 0 }) }

// measureFiles reads both backups through read-only qemu-nbd exports, which also understand
// compressed files and chains.
func measureFiles(ctx context.Context, prev, cur backupFiles) (Measure, error) {
	var m Measure
	var data, changed float64
	noisy, turned, before := 0, 0, 0
	for target, file := range cur.Disks {
		err := func() error {
			now, stop, err := openDisk(ctx, file)
			if err != nil {
				return err
			}
			defer stop()
			runs, err := now.Extents(nbd.Allocation, 0, now.Size())
			if err != nil {
				return err
			}
			var held []span
			var size int64
			for _, r := range runs {
				if !r.Zero() {
					held, size = append(held, span{r.Offset, r.Length}), size+r.Length
				}
			}
			data += float64(size)
			if prev.Disks[target] == "" { // a disk that was added: nothing to compare with
				return nil
			}
			old, stopOld, err := openDisk(ctx, prev.Disks[target])
			if err != nil {
				return err
			}
			defer stopOld()
			a, b := make([]byte, senseBlock), make([]byte, senseBlock)
			// both reads a block now and before; past the end of the old disk there is nothing.
			both := func(off int64) (now2, old2 []byte, err error) {
				n, o := min(senseBlock, now.Size()-off), min(senseBlock, old.Size()-off)
				if _, err := now.ReadAt(a[:n], off); err != nil && err != io.EOF {
					return nil, nil, err
				}
				if o > 0 {
					if _, err := old.ReadAt(b[:o], off); err != nil && err != io.EOF {
						return nil, nil, err
					}
				}
				return a[:n], b[:max(o, 0)], nil
			}
			var look []int64
			if cur.Incremental {
				own, err := ownExtents(ctx, file)
				if err != nil {
					return err
				}
				for _, s := range own {
					changed += float64(s.length)
				}
				look = pick(own, senseSamples)
			} else {
				probe := pick(held, probeBlocks)
				for _, off := range probe {
					x, y, err := both(off)
					if err != nil {
						return err
					}
					if !slices.Equal(x, y) {
						look = append(look, off)
					}
				}
				if len(probe) > 0 {
					changed += float64(size) * float64(len(look)) / float64(len(probe))
				}
			}
			for _, off := range look {
				x, y, err := both(off)
				if err != nil {
					return err
				}
				if empty(x) || slices.Equal(x, y) {
					continue
				}
				m.Samples++
				loud := entropy(x) >= noise
				if loud {
					noisy++
				}
				if !empty(y) {
					before++
					if loud && entropy(y) < readable {
						turned++
					}
				}
			}
			return nil
		}()
		if err != nil {
			return m, fmt.Errorf("disk %s: %w", target, err)
		}
	}
	if data > 0 {
		m.Changed = min(changed/data, 1)
	}
	if m.Samples > 0 {
		m.Noise = float64(noisy) / float64(m.Samples)
	}
	if before > 0 {
		m.Turned = float64(turned) / float64(before)
	}
	return m, nil
}

func openDisk(ctx context.Context, file string) (*nbd.Conn, func(), error) {
	socket, stop, err := nbd.Serve(ctx, file, "qcow2", false)
	if err != nil {
		return nil, nil, err
	}
	c, err := nbd.Dial(ctx, socket, "disk", nbd.Allocation)
	if err != nil {
		_ = stop()
		return nil, nil, err
	}
	return c, func() { _ = c.Close(); _ = stop() }, nil
}
