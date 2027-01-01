// Package ids looks for attacks in the traffic of this host's bridges: Suricata with the rules
// of Emerging Threats, which only listens. It runs as a user of its own whose single right is to
// read packets, and hands its findings over through a socket (docs/traffic.md).
package ids

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	// ErrInvalid is a request that makes no sense, ErrNotFound something that is not there.
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
)

const (
	keepFor     = 28 * 24 * time.Hour
	maxFindings = 2000
	rulesAge    = 24 * time.Hour
)

// Quiet is a rule that is not reported, for one address or ("") at all.
type Quiet struct {
	Rule    int    `json:"rule"`
	Address string `json:"address,omitempty"`
	What    string `json:"what,omitempty"`
}

// Finding is a rule that matched between two addresses.
type Finding struct {
	Rule     int    `json:"rule"`
	What     string `json:"what"`
	Category string `json:"category"`
	// Severity is 1 (worst) to 4, as the rules have it.
	Severity int       `json:"severity"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Port     int       `json:"port,omitempty"` // of the service
	Protocol string    `json:"protocol"`
	Bridge   string    `json:"bridge"`
	Times    int       `json:"times"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
}

// State is what the page shows.
type State struct {
	On      bool     `json:"on"`
	Running bool     `json:"running"`
	Doing   string   `json:"doing,omitempty"` // while it is not running yet
	Error   string   `json:"error,omitempty"`
	Bridges []string `json:"bridges"`
	Rules   int      `json:"rules"`
	// RulesFrom is when the rules were fetched.
	RulesFrom time.Time `json:"rulesFrom,omitzero"`
	Quiet     []Quiet   `json:"quiet"`
	Findings  []Finding `json:"findings"`
}

type saved struct {
	On        bool      `json:"on"`
	Quiet     []Quiet   `json:"quiet"`
	Findings  []Finding `json:"findings"`
	Rules     int       `json:"rules"`
	RulesFrom time.Time `json:"rulesFrom"`
}

// Engine is the program that listens (suricata.go); tests replace it.
type Engine interface {
	// Rules fetches the newest rules and answers with how many there are.
	Rules(ctx context.Context) (int, error)
	// Listen hands over what is found until ctx ends, and calls up once it listens.
	Listen(ctx context.Context, bridges []string, up func(), found func(Finding)) error
}

// Service keeps it running and remembers the findings.
type Service struct {
	Engine  Engine
	Bridges func() []string
	// Found is told about each new finding, and about old ones that come back after a day.
	Found func(Finding)
	Log   *slog.Logger

	file  string
	now   func() time.Time
	every time.Duration
	again time.Duration
	wake  chan struct{}

	mu      sync.Mutex
	st      saved
	dirty   bool
	running bool
	doing   string
	err     string
	bridges []string
}

// Open reads what was kept in dir ("" keeps nothing).
func Open(dir string, e Engine, log *slog.Logger) (*Service, error) {
	s := &Service{Engine: e, Bridges: LinuxBridges, Log: log, now: time.Now, every: 30 * time.Second, again: time.Minute, wake: make(chan struct{}, 1)}
	if dir == "" {
		return s, nil
	}
	s.file = filepath.Join(dir, "ids.json")
	b, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &s.st)
	}
	return s, err
}

// State is a copy for the page, the newest findings first.
func (s *Service) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	x := State{On: s.st.On, Running: s.running, Doing: s.doing, Error: s.err, Bridges: append([]string{}, s.bridges...), Rules: s.st.Rules, RulesFrom: s.st.RulesFrom,
		Quiet: append([]Quiet{}, s.st.Quiet...), Findings: append([]Finding{}, s.st.Findings...)}
	slices.SortFunc(x.Findings, func(a, b Finding) int { return b.Last.Compare(a.Last) })
	return x
}

// Switch turns it on or off.
func (s *Service) Switch(on bool) error {
	s.mu.Lock()
	s.st.On, s.err = on, ""
	err := s.saveLocked()
	s.mu.Unlock()
	s.poke()
	return err
}

// Hush makes a rule quiet, or heard again; what it found already goes with it.
func (s *Service) Hush(q Quiet, quiet bool) error {
	if q.Rule <= 0 {
		return fmt.Errorf("%w: name the rule", ErrInvalid)
	}
	if q.Address != "" {
		a, err := netip.ParseAddr(q.Address)
		if err != nil {
			return fmt.Errorf("%w: %q is not an address", ErrInvalid, q.Address)
		}
		q.Address = a.Unmap().String()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	same := func(o Quiet) bool { return o.Rule == q.Rule && o.Address == q.Address }
	had := slices.ContainsFunc(s.st.Quiet, same)
	if !quiet {
		if !had {
			return fmt.Errorf("%w: this rule is not quiet", ErrNotFound)
		}
		s.st.Quiet = slices.DeleteFunc(s.st.Quiet, same)
		return s.saveLocked()
	}
	if len(q.What) > 300 {
		q.What = strings.ToValidUTF8(q.What[:300], "")
	}
	if !had {
		s.st.Quiet = append(s.st.Quiet, q)
	}
	s.st.Findings = slices.DeleteFunc(s.st.Findings, s.quietLocked)
	return s.saveLocked()
}

// Clear forgets the findings so far.
func (s *Service) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Findings = nil
	return s.saveLocked()
}

func (s *Service) quietLocked(f Finding) bool {
	return slices.ContainsFunc(s.st.Quiet, func(q Quiet) bool {
		return q.Rule == f.Rule && (q.Address == "" || q.Address == f.From || q.Address == f.To)
	})
}

func (s *Service) saveLocked() error {
	s.dirty = false
	if s.file == "" {
		return nil
	}
	b, err := json.Marshal(s.st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.file), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(s.file+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(s.file+".new", s.file)
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) set(running bool, doing string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running, s.doing = running, doing
	if err != nil {
		s.err = err.Error()
	} else if running {
		s.err = ""
	}
}

// take counts one match.
func (s *Service) take(f Finding) {
	s.mu.Lock()
	if s.quietLocked(f) {
		s.mu.Unlock()
		return
	}
	s.dirty = true
	i := slices.IndexFunc(s.st.Findings, func(o Finding) bool { return o.Rule == f.Rule && o.From == f.From && o.To == f.To })
	fresh := i < 0
	if i >= 0 {
		o := &s.st.Findings[i]
		fresh = f.Last.Sub(o.Last) > 24*time.Hour
		f.Times, f.First = o.Times+1, o.First
		*o = f
	} else {
		f.Times, f.First = 1, f.Last
		if len(s.st.Findings) >= maxFindings { // a scan of many addresses does not push out yesterday's: the oldest goes
			old := 0
			for j, o := range s.st.Findings {
				if o.Last.Before(s.st.Findings[old].Last) {
					old = j
				}
			}
			s.st.Findings = slices.Delete(s.st.Findings, old, old+1)
		}
		s.st.Findings = append(s.st.Findings, f)
	}
	s.mu.Unlock()
	if fresh && s.Found != nil {
		s.Found(f)
	}
}

// tidy forgets what is old and writes down what is new.
func (s *Service) tidy() {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, limit := len(s.st.Findings), s.now().Add(-keepFor)
	s.st.Findings = slices.DeleteFunc(s.st.Findings, func(f Finding) bool { return f.Last.Before(limit) })
	if s.dirty || n != len(s.st.Findings) {
		if err := s.saveLocked(); err != nil {
			s.Log.Warn("attacks: the findings are not saved", "err", err)
		}
	}
}

// Fetch gets the newest rules.
func (s *Service) Fetch(ctx context.Context) error {
	n, err := s.Engine.Rules(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Rules, s.st.RulesFrom = n, s.now().UTC()
	return s.saveLocked()
}

// Run listens while it is switched on, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	for ctx.Err() == nil {
		s.mu.Lock()
		on, have, from := s.st.On, s.st.Rules, s.st.RulesFrom
		s.mu.Unlock()
		if !on {
			s.set(false, "", nil)
			s.wait(ctx, time.Hour)
			continue
		}
		if s.now().Sub(from) > rulesAge {
			s.set(false, "Fetching the newest rules…", nil)
			if err := s.Fetch(ctx); err != nil {
				s.Log.Warn("attacks: no new rules", "err", err)
				if have == 0 {
					s.set(false, "", fmt.Errorf("the rules could not be fetched: %w", err))
					s.wait(ctx, s.again)
					continue
				}
				s.mu.Lock() // the old ones do for another hour
				s.st.RulesFrom = s.now().Add(time.Hour - rulesAge).UTC()
				s.mu.Unlock()
			}
		}
		bridges := s.Bridges()
		s.mu.Lock()
		s.bridges = bridges
		s.mu.Unlock()
		if len(bridges) == 0 {
			s.set(false, "", errors.New("this host has no bridge that machines are on"))
			s.wait(ctx, s.again)
			continue
		}
		s.set(false, "Reading the rules…", nil)
		err := s.listen(ctx, bridges)
		s.set(false, "", err)
		if err != nil && ctx.Err() == nil {
			s.Log.Warn("attacks: the listener ended", "err", err)
			s.wait(ctx, s.again)
		}
	}
	s.tidy()
}

// wait ends early when something was changed.
func (s *Service) wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-s.wake:
	case <-t.C:
	}
}

// listen runs the program until it fails (the error) or has to start anew (nil): switched
// off, other bridges, newer rules.
func (s *Service) listen(ctx context.Context, bridges []string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		ended <- s.Engine.Listen(ctx, bridges, func() { s.set(true, "", nil) }, s.take)
	}()
	t := time.NewTicker(s.every)
	defer t.Stop()
	for {
		select {
		case err := <-ended:
			if err == nil {
				err = errors.New("it ended by itself")
			}
			if ctx.Err() != nil {
				err = nil
			}
			return err
		case <-s.wake:
		case <-t.C:
		}
		s.tidy()
		s.mu.Lock()
		stale := !s.st.On || s.now().Sub(s.st.RulesFrom) > rulesAge
		s.mu.Unlock()
		if stale || !slices.Equal(bridges, s.Bridges()) {
			cancel()
			<-ended
			return nil
		}
	}
}

// readEvents reads Suricata's findings, one JSON object a line.
func readEvents(r io.Reader, found func(Finding)) error {
	in := bufio.NewScanner(r)
	in.Buffer(nil, 4<<20)
	for in.Scan() {
		var e struct {
			Time  string `json:"timestamp"`
			Type  string `json:"event_type"`
			In    string `json:"in_iface"`
			From  string `json:"src_ip"`
			FromP int    `json:"src_port"`
			To    string `json:"dest_ip"`
			ToP   int    `json:"dest_port"`
			Proto string `json:"proto"`
			Alert struct {
				Rule     int    `json:"signature_id"`
				What     string `json:"signature"`
				Category string `json:"category"`
				Severity int    `json:"severity"`
			} `json:"alert"`
		}
		if json.Unmarshal(in.Bytes(), &e) != nil || e.Type != "alert" || e.Alert.Rule == 0 {
			continue
		}
		at, err := time.Parse("2006-01-02T15:04:05.999999-0700", e.Time)
		if err != nil {
			at = time.Now()
		}
		f := Finding{Rule: e.Alert.Rule, What: e.Alert.What, Category: e.Alert.Category, Severity: e.Alert.Severity, From: plain(e.From), To: plain(e.To), Protocol: strings.ToLower(e.Proto), Bridge: e.In, Last: at.UTC()}
		if e.FromP > 0 && e.ToP > 0 {
			f.Port = min(e.FromP, e.ToP) // the other one was made up for this connection
		}
		found(f)
	}
	return in.Err()
}

// plain writes an address the short way, as the machines' are.
func plain(s string) string {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap().String()
	}
	return s
}
