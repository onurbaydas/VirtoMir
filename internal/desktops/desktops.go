// Package desktops keeps pools of desktops: machines made from a template, some of them always
// ready, which people open in the browser. In a pool of personal desktops everybody keeps
// theirs; in the other kind a desktop is deleted after use and the next one is as new.
package desktops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

var (
	// ErrInvalid: entered wrongly (422).
	ErrInvalid = errors.New("invalid")
	// ErrNotFound: no such pool or desktop.
	ErrNotFound = errors.New("not found")
	// ErrBusy: refused as things are (409).
	ErrBusy = errors.New("refused")
)

type problem struct {
	kind error
	msg  string
}

func (p problem) Error() string        { return p.msg }
func (p problem) Is(target error) bool { return target == p.kind }

func invalidf(format string, a ...any) error { return problem{ErrInvalid, fmt.Sprintf(format, a...)} }
func busyf(format string, a ...any) error    { return problem{ErrBusy, fmt.Sprintf(format, a...)} }

// Kinds of pools.
const (
	// Personal: whoever gets a desktop keeps it.
	Personal = "personal"
	// Fresh: a desktop is deleted after use.
	Fresh = "fresh"
)

// Pool is desktops made from one template.
type Pool struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Template is the UUID of the machine they are copies of.
	Template string `json:"template"`
	// Max desktops, and how many of them wait for somebody.
	Max   int `json:"max"`
	Ready int `json:"ready"`
	// VCPUs and MemoryMiB of each (0: as in the template).
	VCPUs     int    `json:"vcpus"`
	MemoryMiB uint64 `json:"memoryMiB"`
	// IdleMinutes after its screen was closed a desktop is given back (fresh) or shut down
	// (personal). 0: never.
	IdleMinutes int       `json:"idleMinutes"`
	Created     time.Time `json:"created"`
}

// Desktop is one machine of a pool.
type Desktop struct {
	UUID string `json:"uuid"` // "" while it is being made
	Name string `json:"name"`
	Pool string `json:"pool"`
	// User has it; "": it waits for somebody.
	User string `json:"user,omitempty"`
	// Template it was made from: after a change of the pool's, unused ones are made again.
	Template string    `json:"template"`
	Since    time.Time `json:"since,omitzero"` // of its user
	// Seen is when its screen was last open.
	Seen time.Time `json:"seen,omitzero"`
	// Ran: it was seen running, so "off" means that somebody shut it down.
	Ran bool `json:"ran,omitempty"`
	// Gone: it is being deleted.
	Gone bool `json:"gone,omitempty"`
}

type state struct {
	Pools    []Pool    `json:"pools"`
	Desktops []Desktop `json:"desktops"`
}

func check(s *state) error {
	if s.Pools == nil {
		s.Pools = []Pool{}
	}
	if s.Desktops == nil {
		s.Desktops = []Desktop{}
	}
	return nil
}

// Machine is what the service needs to know of one.
type Machine struct {
	UUID, Name string
	Running    bool
	Off        bool
	Template   bool
	LinkedFrom string
	VCPUs      int
	MemoryMiB  uint64
}

// Host makes and removes machines.
type Host interface {
	Machines() ([]Machine, error)
	// Make copies a template into a linked, running machine.
	Make(ctx context.Context, template, name string, vcpus int, memoryMiB uint64) (uuid string, err error)
	Start(uuid string) error
	// Shutdown asks the system inside to stop.
	Shutdown(uuid string) error
	// Delete removes a machine with its own disks.
	Delete(uuid string) error
	// MemoryMiB of the host (0: not known).
	MemoryMiB() uint64
}

const (
	every = 10 * time.Second
	// again is how long a pool waits after a desktop could not be made.
	again = 2 * time.Minute
)

// Service keeps the pools of one host.
type Service struct {
	host Host
	log  *slog.Logger
	doc  *shared.Doc[state]
	turn sync.Mutex // one look at a time
	wake chan struct{}

	mu       sync.Mutex
	open     map[string]int // screens open per machine
	problems map[string]string
	failed   map[string]time.Time
	now      func() time.Time
}

// Open loads what is kept in dir ("" keeps nothing); usable when err is not nil.
func Open(dir string, host Host, log *slog.Logger) (*Service, error) {
	file := ""
	if dir != "" {
		file = filepath.Join(dir, "desktops.json")
	}
	s := &Service{host: host, log: log, wake: make(chan struct{}, 1), open: map[string]int{}, problems: map[string]string{}, failed: map[string]time.Time{}, now: time.Now}
	var err error
	if s.doc, err = shared.Open("desktop pools", file, check); s.doc == nil {
		s.doc, _ = shared.Open("desktop pools", "", check)
	}
	return s, err
}

// Run keeps the pools filled.
func (s *Service) Run(ctx context.Context) {
	s.resume()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if len(s.doc.Get().Pools) > 0 || len(s.doc.Get().Desktops) > 0 {
			s.Look(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
	}
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// resume removes what was half made when VirtoMir stopped: a machine with the name that was
// written down, made from that template.
func (s *Service) resume() {
	var half []Desktop
	for _, d := range s.doc.Get().Desktops {
		if d.UUID == "" {
			half = append(half, d)
		}
	}
	if len(half) == 0 {
		return
	}
	ms, err := s.host.Machines()
	if err != nil {
		s.log.Warn("desktops", "err", err)
		return
	}
	for _, d := range half {
		for _, m := range ms {
			if m.Name == d.Name && strings.EqualFold(m.LinkedFrom, d.Template) {
				if err := s.host.Delete(m.UUID); err != nil {
					s.log.Warn("remove a half-made desktop", "name", d.Name, "err", err)
				}
			}
		}
		s.forget(func(x Desktop) bool { return x.UUID == "" && x.Name == d.Name })
	}
}

func (s *Service) change(fn func(*state) error) error {
	_, err := s.doc.Change(fn)
	return err
}

func (s *Service) forget(which func(Desktop) bool) {
	if err := s.change(func(st *state) error {
		st.Desktops = slices.DeleteFunc(st.Desktops, which)
		return nil
	}); err != nil {
		s.log.Warn("desktops", "err", err)
	}
}

// Info is a pool with its desktops.
type Info struct {
	Pool
	TemplateName string    `json:"templateName"`
	Desktops     []Desktop `json:"desktops"`
	// Problem is why no desktop could be made.
	Problem string `json:"problem,omitempty"`
}

// Pools with what is in them.
func (s *Service) Pools() []Info {
	st := s.doc.Get()
	names := map[string]string{}
	if ms, err := s.host.Machines(); err == nil {
		for _, m := range ms {
			names[strings.ToLower(m.UUID)] = m.Name
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Info{}
	for _, p := range st.Pools {
		i := Info{Pool: p, TemplateName: names[strings.ToLower(p.Template)], Desktops: []Desktop{}, Problem: s.problems[p.ID]}
		for _, d := range st.Desktops {
			if d.Pool == p.ID {
				if s.open[d.UUID] > 0 {
					d.Seen = s.now().UTC()
				}
				i.Desktops = append(i.Desktops, d)
			}
		}
		slices.SortFunc(i.Desktops, func(a, b Desktop) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, i)
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// idRE: machine names start with it.
var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,29}$`)

// Save adds a pool (isNew) or changes one.
func (s *Service) Save(p Pool, isNew bool) (Pool, error) {
	p.Name = strings.TrimSpace(p.Name)
	switch {
	case !idRE.MatchString(p.ID) || strings.HasSuffix(p.ID, "-"):
		return p, invalidf("a pool's short name has 2 to 30 lower-case letters, digits and dashes: its machines are called like it")
	case p.Name == "" || len(p.Name) > 80:
		return p, invalidf("a pool needs a name of at most 80 characters")
	case p.Kind != Personal && p.Kind != Fresh:
		return p, invalidf("desktops are personal or fresh")
	case p.Max < 1 || p.Max > 500:
		return p, invalidf("a pool has 1 to 500 desktops")
	case p.Ready < 0 || p.Ready > p.Max:
		return p, invalidf("between 0 and %d desktops can wait ready", p.Max)
	case p.VCPUs < 0 || p.VCPUs > 256:
		return p, invalidf("a desktop has 1 to 256 CPUs")
	case p.IdleMinutes < 0 || p.IdleMinutes > 0 && p.IdleMinutes < 5:
		return p, invalidf("a closed desktop waits at least 5 minutes: a connection can break")
	}
	ms, err := s.host.Machines()
	if err != nil {
		return p, err
	}
	i := slices.IndexFunc(ms, func(m Machine) bool { return strings.EqualFold(m.UUID, p.Template) })
	if i < 0 {
		return p, invalidf("choose a template")
	}
	if !ms[i].Template {
		return p, invalidf("%s is not a template", ms[i].Name)
	}
	p.Template = ms[i].UUID
	mem := p.MemoryMiB
	if mem == 0 {
		mem = ms[i].MemoryMiB
	}
	if mem < 256 {
		return p, invalidf("a desktop needs at least 256 MiB of memory")
	}
	if all := s.host.MemoryMiB(); all > 0 && mem*uint64(p.Max) > all {
		return p, invalidf("%d desktops of %d MiB need more memory than this host has (%d MiB)", p.Max, mem, all)
	}
	err = s.change(func(st *state) error {
		at := slices.IndexFunc(st.Pools, func(x Pool) bool { return x.ID == p.ID })
		switch {
		case isNew && at >= 0:
			return busyf("a pool %s is there already", p.ID)
		case isNew:
			p.Created = s.now().UTC()
			st.Pools = append(st.Pools, p)
		case at < 0:
			return problem{ErrNotFound, "no such pool"}
		case st.Pools[at].Kind != p.Kind && slices.ContainsFunc(st.Desktops, func(d Desktop) bool { return d.Pool == p.ID && d.User != "" }):
			return busyf("somebody has a desktop of this pool: its kind stays until they are given back") // or personal ones would be deleted
		default:
			p.Created = st.Pools[at].Created
			st.Pools[at] = p
		}
		return nil
	})
	if err == nil {
		s.mu.Lock()
		delete(s.failed, p.ID)
		delete(s.problems, p.ID)
		s.mu.Unlock()
		s.poke()
	}
	return p, err
}

// Delete removes a pool with all of its desktops.
func (s *Service) Delete(ctx context.Context, id string, report func(string)) error {
	s.turn.Lock()
	defer s.turn.Unlock()
	if err := s.change(func(st *state) error {
		n := len(st.Pools)
		if st.Pools = slices.DeleteFunc(st.Pools, func(p Pool) bool { return p.ID == id }); len(st.Pools) == n {
			return problem{ErrNotFound, "no such pool"}
		}
		for i := range st.Desktops {
			if st.Desktops[i].Pool == id {
				st.Desktops[i].Gone = true
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var errs error
	for _, d := range s.doc.Get().Desktops {
		if d.Pool == id && d.UUID != "" && ctx.Err() == nil {
			report("Deleting " + d.Name + "…")
			errs = errors.Join(errs, s.remove(d))
		}
	}
	return errs // what is left is tried again at every look
}

// remove deletes a desktop's machine and forgets it. One that is gone already is forgotten.
func (s *Service) remove(d Desktop) error {
	ms, err := s.host.Machines()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(ms, func(m Machine) bool { return strings.EqualFold(m.UUID, d.UUID) }) {
		if err := s.host.Delete(d.UUID); err != nil {
			return fmt.Errorf("delete %s: %w", d.Name, err)
		}
	}
	s.forget(func(x Desktop) bool { return x.UUID == d.UUID })
	return nil
}

// Opened counts an open screen; call what it returns when it closes.
func (s *Service) Opened(uuid string) func() {
	uuid = strings.ToLower(uuid)
	if !slices.ContainsFunc(s.doc.Get().Desktops, func(d Desktop) bool { return d.UUID == uuid }) {
		return func() {}
	}
	s.mu.Lock()
	s.open[uuid]++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.open[uuid]--; s.open[uuid] <= 0 {
			delete(s.open, uuid)
		}
		s.mu.Unlock()
		s.touch(uuid)
	}
}

func (s *Service) touch(uuid string) {
	if err := s.change(func(st *state) error {
		for i := range st.Desktops {
			if st.Desktops[i].UUID == uuid {
				st.Desktops[i].Seen = s.now().UTC()
			}
		}
		return nil
	}); err != nil {
		s.log.Warn("desktops", "err", err)
	}
}

// Of are the desktops somebody has.
func (s *Service) Of(user string) []Desktop {
	return slices.DeleteFunc(s.doc.Get().Desktops, func(d Desktop) bool { return user == "" || d.User != user || d.Gone })
}

// Pool by ID.
func (s *Service) Pool(id string) (Pool, error) {
	for _, p := range s.doc.Get().Pools {
		if p.ID == id {
			return p, nil
		}
	}
	return Pool{}, problem{ErrNotFound, "no such pool"}
}

// Claim gives somebody their desktop of a pool: the one they have, else one that waits, else a
// new one. It is running, or starting, when it returns.
func (s *Service) Claim(ctx context.Context, pool, user string) (Desktop, error) {
	if user == "" {
		return Desktop{}, invalidf("a desktop is for somebody who is signed in")
	}
	p, err := s.Pool(pool)
	if err != nil {
		return Desktop{}, err
	}
	s.turn.Lock()
	defer s.turn.Unlock()
	defer s.poke() // somebody took one that waited: make the next
	ms, err := s.host.Machines()
	if err != nil {
		return Desktop{}, err
	}
	byID := map[string]Machine{}
	for _, m := range ms {
		byID[strings.ToLower(m.UUID)] = m
	}
	var got Desktop
	err = s.change(func(st *state) error {
		best := -1
		for i, d := range st.Desktops {
			m, there := byID[d.UUID]
			if d.Pool != pool || d.Gone || !there {
				continue
			}
			// A fresh one that is off was shut down by its user: that one is over.
			if d.User == user && !(p.Kind == Fresh && d.Ran && m.Off) {
				got = d
				return nil
			}
			if d.User == "" && d.Template == p.Template && (best < 0 || m.Running && !byID[st.Desktops[best].UUID].Running) {
				best = i
			}
		}
		if best < 0 {
			return errNone
		}
		d := &st.Desktops[best]
		d.User, d.Since, d.Seen = user, s.now().UTC(), s.now().UTC()
		got = *d
		return nil
	})
	if errors.Is(err, errNone) {
		if got, err = s.make(ctx, p, user); err != nil {
			return Desktop{}, err
		}
		return got, nil
	}
	if err != nil {
		return Desktop{}, err
	}
	if m := byID[got.UUID]; m.Off {
		if err := s.host.Start(got.UUID); err != nil {
			return got, err
		}
	}
	s.touch(got.UUID)
	return got, nil
}

var errNone = errors.New("none waits")

// make adds a desktop to a pool. turn is held. It is written down before it exists, so that a
// crash leaves nothing unknown behind.
func (s *Service) make(ctx context.Context, p Pool, user string) (Desktop, error) {
	ms, err := s.host.Machines()
	if err != nil {
		return Desktop{}, err
	}
	taken := map[string]bool{}
	for _, m := range ms {
		taken[m.Name] = true
	}
	d := Desktop{Pool: p.ID, User: user, Template: p.Template}
	if err := s.change(func(st *state) error {
		n := 0
		for _, x := range st.Desktops {
			if x.Pool == p.ID {
				n++
			}
			taken[x.Name] = true
		}
		if n >= p.Max {
			return busyf("all %d desktops of %s are in use", p.Max, p.Name)
		}
		for i := 1; d.Name == "" || taken[d.Name]; i++ {
			d.Name = p.ID + "-" + strconv.Itoa(i)
		}
		st.Desktops = append(st.Desktops, d)
		return nil
	}); err != nil {
		return d, err
	}
	uuid, err := s.host.Make(ctx, p.Template, d.Name, p.VCPUs, p.MemoryMiB)
	if err != nil {
		if uuid != "" { // made, but it does not start
			err = errors.Join(err, s.host.Delete(uuid))
		}
		s.forget(func(x Desktop) bool { return x.UUID == "" && x.Name == d.Name })
		return d, err
	}
	d.UUID = strings.ToLower(uuid)
	if user != "" {
		d.Since, d.Seen = s.now().UTC(), s.now().UTC()
	}
	return d, s.change(func(st *state) error {
		for i := range st.Desktops {
			if st.Desktops[i].UUID == "" && st.Desktops[i].Name == d.Name {
				st.Desktops[i] = d
			}
		}
		return nil
	})
}

// Release gives a desktop back: its machine is deleted, and the pool makes a new one. user ""
// is an admin, who may take any.
func (s *Service) Release(uuid, user string) error {
	uuid = strings.ToLower(uuid)
	err := s.change(func(st *state) error {
		for i := range st.Desktops {
			d := &st.Desktops[i]
			if d.UUID != uuid || uuid == "" {
				continue
			}
			if user != "" && d.User != user {
				break
			}
			if user != "" {
				for _, p := range st.Pools {
					if p.ID == d.Pool && p.Kind == Personal {
						return busyf("a personal desktop is deleted by an admin")
					}
				}
			}
			d.Gone = true
			return nil
		}
		return problem{ErrNotFound, "no such desktop"}
	})
	s.poke()
	return err
}

// Look does one round over all pools.
func (s *Service) Look(ctx context.Context) {
	s.turn.Lock()
	defer s.turn.Unlock()
	ms, err := s.host.Machines()
	if err != nil {
		return // libvirt is away: that says nothing about the desktops
	}
	byID := map[string]Machine{}
	for _, m := range ms {
		byID[strings.ToLower(m.UUID)] = m
	}
	st := s.doc.Get()
	pools := map[string]Pool{}
	for _, p := range st.Pools {
		pools[p.ID] = p
	}
	now := s.now()
	for _, d := range st.Desktops {
		if d.UUID == "" {
			continue
		}
		m, there := byID[d.UUID]
		if !there { // somebody deleted the machine
			s.forget(func(x Desktop) bool { return x.UUID == d.UUID })
			continue
		}
		p, known := pools[d.Pool]
		s.mu.Lock()
		open := s.open[d.UUID] > 0
		s.mu.Unlock()
		idle := known && p.IdleMinutes > 0 && d.User != "" && !open && now.Sub(d.Seen) > time.Duration(p.IdleMinutes)*time.Minute
		switch {
		case !known || d.Gone,
			d.User == "" && d.Template != p.Template,          // an old one nobody has
			d.User != "" && p.Kind == Fresh && d.Ran && m.Off, // its user shut it down
			p.Kind == Fresh && idle:
			if err := s.remove(d); err != nil {
				s.log.Warn("desktops", "err", err)
			}
		case p.Kind == Personal && idle && m.Running:
			if err := s.host.Shutdown(d.UUID); err != nil {
				s.log.Warn("shut down an unused desktop", "name", d.Name, "err", err)
			}
		case m.Running && !d.Ran:
			if err := s.change(func(st *state) error {
				for i := range st.Desktops {
					if st.Desktops[i].UUID == d.UUID {
						st.Desktops[i].Ran = true
					}
				}
				return nil
			}); err != nil {
				s.log.Warn("desktops", "err", err)
			}
		case d.User == "" && m.Off: // one that waits has to be up, also after a restart of the host
			if err := s.host.Start(d.UUID); err != nil {
				s.log.Warn("start a desktop", "name", d.Name, "err", err)
			}
		}
	}
	for _, p := range st.Pools {
		s.fill(ctx, p)
	}
}

// fill makes one desktop if too few wait; the next look makes the next, so that somebody who
// wants theirs meanwhile does not wait for all. One that is too many is left for somebody.
func (s *Service) fill(ctx context.Context, p Pool) {
	s.mu.Lock()
	wait := s.now().Sub(s.failed[p.ID]) < again
	s.mu.Unlock()
	if wait {
		return
	}
	all, ready := 0, 0
	for _, d := range s.doc.Get().Desktops {
		if d.Pool == p.ID {
			all++
			if d.User == "" && !d.Gone {
				ready++
			}
		}
	}
	if ready >= p.Ready || all >= p.Max || ctx.Err() != nil {
		return
	}
	_, err := s.make(ctx, p, "")
	s.mu.Lock()
	delete(s.problems, p.ID)
	if err != nil {
		s.failed[p.ID], s.problems[p.ID] = s.now(), err.Error()
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("make a desktop", "pool", p.ID, "err", err)
		return
	}
	s.poke()
}
