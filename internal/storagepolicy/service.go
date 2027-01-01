package storagepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/history"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Host is what the service needs from the virtualization layer (*virt.Client).
type Host interface {
	DiskPlaces() ([]virt.DiskPlace, error)
	ListPools() ([]virt.Pool, error)
	SetDiskQoSLive(uuid, target string, q virt.DiskIoTune) error
}

// History keeps the load of each disk (*history.Store).
type History interface {
	Add(name string, t time.Time, v float64)
	Query(names []string, rng time.Duration, now time.Time) (history.Result, error)
}

// Event is something the service did, or would do, and why.
type Event struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"` // limit, release, proposal, move, error
	Name   string    `json:"name"`
	Target string    `json:"target"`
	Text   string    `json:"text"`
}

type data struct {
	Tiering Tiering              `json:"tiering"`
	Noisy   Noisy                `json:"noisy"`
	Copies  map[string]int       `json:"copies"` // pools whose copies an administrator stated
	Moved   map[string]time.Time `json:"moved"`
	Caps    []Cap                `json:"caps"`
	Events  []Event              `json:"events"` // newest first
}

const keepEvents = 200

// Service watches this host's disks.
type Service struct {
	host  Host
	hist  History
	log   *slog.Logger
	path  string
	Rules *sharedstore.Store[Rule]
	As    *sharedstore.Store[Assignment]
	// Tiers and Copies: the tier of each pool, and the copies its storage keeps when that can
	// be found out (0: no).
	Tiers  func() map[string]string
	Copies func(virt.Pool) int
	// StartMove moves a disk in the background and calls done at the end; nil: only proposals.
	StartMove func(m Move, done func(error))

	mu      sync.Mutex
	d       data
	places  []virt.DiskPlace
	at      time.Time
	watcher Watcher
	latest  *live.Snapshot
	moving  bool
	told    map[string]time.Time // proposals that were written down
}

// Open reads the service's files next to prefix (…/storagerules).
func Open(prefix string, host Host, hist History, log *slog.Logger) (*Service, error) {
	s := &Service{host: host, hist: hist, log: log, path: prefix + ".json", told: map[string]time.Time{},
		d: data{Tiering: DefaultTiering(), Noisy: DefaultNoisy()}}
	var errs []error
	var err error
	if s.Rules, err = sharedstore.Open[Rule]("storage rule", prefix+"-rules.json"); s.Rules == nil {
		return nil, err
	}
	errs = append(errs, err)
	if s.As, err = sharedstore.Open[Assignment]("storage rule assignment", prefix+"-assigned.json"); s.As == nil {
		return nil, err
	}
	errs = append(errs, err)
	raw, err := os.ReadFile(s.path)
	if err == nil {
		if err = json.Unmarshal(raw, &s.d); err != nil {
			s.d = data{Tiering: DefaultTiering(), Noisy: DefaultNoisy()}
			err = atomicfile.Quarantine(s.path, err)
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if s.d.Copies == nil {
		s.d.Copies = map[string]int{}
	}
	if s.d.Moved == nil {
		s.d.Moved = map[string]time.Time{}
	}
	return s, errors.Join(errs...)
}

func (s *Service) saveLocked() error {
	raw, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, raw, 0o600)
}

func (s *Service) noteLocked(kind, name, target, text string) {
	s.d.Events = append([]Event{{time.Now().UTC(), kind, name, target, text}}, s.d.Events...)
	s.d.Events = s.d.Events[:min(len(s.d.Events), keepEvents)]
	if err := s.saveLocked(); err != nil {
		s.log.Warn("save storage rules", "err", err)
	}
}

// Settings of the automatisms.
type Settings struct {
	Tiering Tiering        `json:"tiering"`
	Noisy   Noisy          `json:"noisy"`
	Copies  map[string]int `json:"copies"`
}

// Settings returns them.
func (s *Service) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Settings{s.d.Tiering, s.d.Noisy, maps.Clone(s.d.Copies)}
}

// SetSettings changes them.
func (s *Service) SetSettings(n Settings) error {
	if err := errors.Join(n.Tiering.Check(), n.Noisy.Check()); err != nil {
		return err
	}
	for p, c := range n.Copies {
		if virt.CheckName("Pool", p) != nil || c < 0 || c > 10 {
			return sharedstore.Invalidf("a pool keeps 1 to 10 copies")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Tiering, s.d.Noisy, s.d.Copies = n.Tiering, n.Noisy, map[string]int{}
	for p, c := range n.Copies {
		if c > 0 {
			s.d.Copies[p] = c
		}
	}
	return s.saveLocked()
}

// Events are the last things that happened, newest first.
func (s *Service) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event{}, s.d.Events...)
}

// Caps are the temporary limits that are set.
func (s *Service) Caps() []Cap {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Cap{}, s.d.Caps...)
}

// Pools is what is known about each pool.
func (s *Service) Pools() ([]PoolFacts, error) {
	pools, err := s.host.ListPools()
	if err != nil {
		return nil, err
	}
	stated := s.Settings().Copies
	tiers := map[string]string{}
	if s.Tiers != nil {
		tiers = s.Tiers()
	}
	out := []PoolFacts{}
	for _, p := range pools {
		f := PoolFacts{Name: p.Name, Type: p.Type, Tier: tiers[p.Name], Copies: stated[p.Name], AvailableBytes: p.AvailableBytes, Active: p.Active,
			Files: slices.Contains([]string{"dir", "fs", "netfs"}, p.Type)}
		if f.Copies == 0 && s.Copies != nil {
			f.Copies = s.Copies(p)
		}
		out = append(out, f)
	}
	return out, nil
}

// Places are the disks, looked up at most every 30 seconds.
func (s *Service) Places(fresh bool) ([]virt.DiskPlace, error) {
	s.mu.Lock()
	if !fresh && time.Since(s.at) < 30*time.Second {
		defer s.mu.Unlock()
		return slices.Clone(s.places), nil
	}
	s.mu.Unlock()
	p, err := s.host.DiskPlaces()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.places, s.at = p, time.Now()
	return slices.Clone(p), nil
}

func (s *Service) ruleOf(machine, target string) (Rule, bool) {
	return RuleFor(s.Rules.List(), s.As.List(), machine, target)
}

// Verdicts holds every disk that has a rule against it. A temporary limit of the watcher does
// not count: the disk's own limits do.
func (s *Service) Verdicts() ([]Verdict, error) {
	places, err := s.Places(true)
	if err != nil {
		return nil, err
	}
	pools, err := s.Pools()
	if err != nil {
		return nil, err
	}
	caps := s.Caps()
	out := []Verdict{}
	for _, d := range places {
		r, ok := s.ruleOf(d.Machine, d.Target)
		if !ok {
			continue
		}
		if i := slices.IndexFunc(caps, func(c Cap) bool { return DiskID(c.Machine, c.Target) == DiskID(d.Machine, d.Target) }); i >= 0 {
			own := caps[i].Before
			d.IoTune = &own
		}
		out = append(out, Judge(r, d, pools))
	}
	return out, nil
}

// Series is the name of a disk's load in the metric history.
func Series(machine, target string) string { return "disk." + DiskID(machine, target) + ".iops" }

// Observe takes the live sample; it is called on the sampling goroutine and must be quick.
func (s *Service) Observe(snap live.Snapshot) {
	if !snap.Connected {
		return
	}
	for _, d := range snap.Domains {
		for _, x := range d.Disks {
			s.hist.Add(Series(d.UUID, x.Name), snap.Time, x.ReadIops+x.WriteIops)
		}
	}
	s.mu.Lock()
	s.latest = &snap
	s.mu.Unlock()
}

// Moves proposes moves between tiers from the last days.
func (s *Service) Moves(now time.Time) ([]Move, error) {
	cfg := s.Settings().Tiering
	places, err := s.Places(false)
	if err != nil {
		return nil, err
	}
	pools, err := s.Pools()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(places))
	for i, d := range places {
		names[i] = Series(d.Machine, d.Target)
	}
	res, err := s.hist.Query(names, time.Duration(cfg.Days)*24*time.Hour, now)
	if err != nil {
		return nil, err
	}
	heat := map[string]Heat{}
	for i, d := range places {
		heat[DiskID(d.Machine, d.Target)] = HeatOf(res.Series[names[i]])
	}
	s.mu.Lock()
	moved := maps.Clone(s.d.Moved)
	s.mu.Unlock()
	return PlanMoves(cfg, places, pools, heat, moved, s.ruleOf, now), nil
}

// MarkMoved keeps a disk where it is now for a while.
func (s *Service) MarkMoved(machine, target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Moved[DiskID(machine, target)] = time.Now().UTC()
	s.at = time.Time{}
	_ = s.saveLocked()
}

// Run watches until ctx ends. Limits a crash left behind are in the file and are released.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	lastTier := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.watch(now)
			if now.Sub(lastTier) >= 10*time.Minute {
				lastTier = now
				s.tier(now)
			}
		}
	}
}

func (s *Service) watch(now time.Time) {
	cfg := s.Settings().Noisy
	caps := s.Caps()
	if cfg.Mode != Auto {
		for _, c := range caps { // switched off: every limit goes
			s.release(c, "Automatic limits were switched off.")
		}
		if cfg.Mode == Off {
			return
		}
		caps = nil
	}
	s.mu.Lock()
	snap := s.latest
	s.mu.Unlock()
	if snap == nil || now.Sub(snap.Time) > 15*time.Second {
		return
	}
	places, err := s.Places(false)
	if err != nil {
		return
	}
	pool, own := map[string]string{}, map[string]virt.DiskIoTune{}
	for _, p := range places {
		pool[DiskID(p.Machine, p.Target)] = p.Pool
		if p.IoTune != nil {
			own[DiskID(p.Machine, p.Target)] = *p.IoTune
		}
	}
	var loads []Load
	for _, d := range snap.Domains {
		for _, x := range d.Disks {
			loads = append(loads, Load{Machine: d.UUID, Name: d.Name, Target: x.Name, Pool: pool[DiskID(d.UUID, x.Name)], IOPS: x.ReadIops + x.WriteIops,
				Bps: x.ReadBps + x.WriteBps, LatencyMs: max(x.ReadLatencyMs, x.WriteLatencyMs)})
		}
	}
	for _, st := range s.watcher.Observe(cfg, now, loads, func(m, t string) virt.DiskIoTune { return own[DiskID(m, t)] }, caps) {
		switch {
		case st.Release:
			s.release(st.Cap, "The other disks are well again, or limiting it did not help them.")
		case cfg.Mode == Propose:
			s.tell("noisy "+DiskID(st.Cap.Machine, st.Cap.Target), time.Hour, "proposal", st.Cap.Name, st.Cap.Target, st.Cap.Reason+" Limiting it for a while would help them.")
		default:
			s.cap(st.Cap)
		}
	}
}

// tell writes a proposal down once in a while.
func (s *Service) tell(key string, every time.Duration, kind, name, target, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.told[key]) < every {
		return
	}
	s.told[key] = time.Now()
	s.noteLocked(kind, name, target, text)
}

func (s *Service) cap(c Cap) {
	// Written down first: a crash in between leaves a release too many, not a limit too many.
	s.mu.Lock()
	s.d.Caps = append(s.d.Caps, c)
	s.noteLocked("limit", c.Name, c.Target, c.Reason)
	s.mu.Unlock()
	if err := s.host.SetDiskQoSLive(c.Machine, c.Target, c.Limit); err != nil {
		s.mu.Lock()
		s.d.Caps = slices.DeleteFunc(s.d.Caps, func(x Cap) bool { return x == c })
		s.noteLocked("error", c.Name, c.Target, "The limit could not be set: "+err.Error())
		s.mu.Unlock()
	}
}

func (s *Service) release(c Cap, why string) {
	places, err := s.Places(true)
	if err != nil {
		return // libvirt is away: next time
	}
	i := slices.IndexFunc(places, func(p virt.DiskPlace) bool { return DiskID(p.Machine, p.Target) == DiskID(c.Machine, c.Target) })
	// Only a limit that is still ours is taken back; one somebody set meanwhile stays.
	if i >= 0 && places[i].Running && places[i].IoTune != nil && *places[i].IoTune == c.Limit {
		if err := s.host.SetDiskQoSLive(c.Machine, c.Target, c.Before); err != nil {
			s.tell("release "+DiskID(c.Machine, c.Target), 10*time.Minute, "error", c.Name, c.Target, "The limit could not be taken back yet: "+err.Error())
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Caps = slices.DeleteFunc(s.d.Caps, func(x Cap) bool { return x == c })
	s.noteLocked("release", c.Name, c.Target, why)
	s.at = time.Time{}
}

// Release takes a temporary limit back at an administrator's request.
func (s *Service) Release(machine, target string) error {
	for _, c := range s.Caps() {
		if DiskID(c.Machine, c.Target) == DiskID(machine, target) {
			s.release(c, "An administrator took the limit back.")
			return nil
		}
	}
	return sharedstore.Invalidf("this disk has no temporary limit")
}

func (s *Service) tier(now time.Time) {
	cfg := s.Settings().Tiering
	if cfg.Mode == Off {
		return
	}
	moves, err := s.Moves(now)
	if err != nil || len(moves) == 0 {
		return
	}
	if cfg.Mode == Propose || s.StartMove == nil {
		for _, m := range moves {
			s.tell("tier "+DiskID(m.Machine, m.Target), 24*time.Hour, "proposal", m.Name, m.Target, m.Reason+" It would be better kept in "+m.To+".")
		}
		return
	}
	s.mu.Lock()
	recent := 0
	for _, t := range s.d.Moved {
		if now.Sub(t) < 24*time.Hour {
			recent++
		}
	}
	if s.moving || recent >= cfg.PerNight || !cfg.Open(now) {
		s.mu.Unlock()
		return
	}
	m := moves[0]
	s.moving = true
	// Also a move that fails counts, so that it is not tried every ten minutes.
	s.d.Moved[DiskID(m.Machine, m.Target)] = now.UTC()
	s.noteLocked("move", m.Name, m.Target, m.Reason+" Moving it to "+m.To+".")
	s.mu.Unlock()
	s.StartMove(m, func(err error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.moving, s.at = false, time.Time{}
		if err != nil {
			s.noteLocked("error", m.Name, m.Target, "It was not moved: "+err.Error())
		}
	})
}

// DropMachine forgets what was assigned to a machine that no longer exists.
func (s *Service) DropMachine(uuid string) {
	for _, a := range s.As.List() {
		if strings.EqualFold(a.Machine, uuid) {
			_ = s.As.Delete(a.Key())
		}
	}
}
