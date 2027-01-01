package standby

// Extra machines in the cloud while there is too much to do here.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/clouds"
)

// Rule makes machines in the cloud when something here is busy, and deletes them afterwards.
type Rule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	On      bool   `json:"on"`
	Account string `json:"account"`
	Region  string `json:"region"`
	Size    string `json:"size"`
	// Image is one with the application in it: it is not installed here.
	Image   string `json:"image"`
	Network string `json:"network"`
	SSHKey  string `json:"sshKey"`
	// Metric is cpu or memory, of Machines together or of the whole host.
	Metric   string   `json:"metric"`
	Machines []string `json:"machines"`
	// Above this percentage for Minutes one machine is made, below Below one is deleted.
	Above   int `json:"above"`
	Below   int `json:"below"`
	Minutes int `json:"minutes"`
	// Max machines at once: the most this can cost.
	Max int `json:"max"`
	// Service (internal/connect) sends them work on Port; "": nothing does.
	Service string `json:"service"`
	Port    int    `json:"port"`

	Out []Spare `json:"out"`
	// Problem is why the last step failed.
	Problem string `json:"problem,omitempty"`
}

// RuleInfo is a rule and how things stand.
type RuleInfo struct {
	Rule
	// Now is the percentage; Known: it could be measured.
	Now   float64 `json:"now"`
	Known bool    `json:"known"`
}

const (
	lookEvery = 15 * time.Second
	// pause after something failed, so that a cloud is not asked for ever.
	pause = 10 * time.Minute
)

// RunOverflow looks after the rules.
func (s *Service) RunOverflow(ctx context.Context) {
	t := time.NewTicker(lookEvery)
	defer t.Stop()
	for {
		for _, r := range s.doc.Get().Rules {
			if ctx.Err() == nil {
				s.Look(ctx, r.ID)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) measure(r Rule) (float64, bool) {
	l, ok := s.host.Load(r.Machines)
	if r.Metric == "memory" {
		return l.Memory, ok
	}
	return l.CPU, ok
}

// Rules of this host.
func (s *Service) Rules() []RuleInfo {
	out := []RuleInfo{}
	for _, r := range s.doc.Get().Rules {
		x := RuleInfo{Rule: r}
		x.Now, x.Known = s.measure(r)
		if x.Out == nil {
			x.Out = []Spare{}
		}
		if x.Machines == nil {
			x.Machines = []string{}
		}
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b RuleInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (s *Service) rule(id string) (Rule, error) {
	for _, r := range s.doc.Get().Rules {
		if r.ID == id {
			return r, nil
		}
	}
	return Rule{}, missingf("there is no such rule")
}

func (s *Service) changeRule(id string, fn func(*Rule)) error {
	return s.change(func(st *state) error {
		for i := range st.Rules {
			if st.Rules[i].ID == id {
				fn(&st.Rules[i])
				return nil
			}
		}
		return missingf("there is no such rule")
	})
}

// SaveRule adds a rule (no ID) or changes one.
func (s *Service) SaveRule(r Rule) (Rule, error) {
	r.Name = strings.TrimSpace(r.Name)
	if _, err := s.account(r.Account); err != nil {
		return r, err
	}
	switch {
	case r.Name == "" || len(r.Name) > 60:
		return r, invalidf("a rule needs a name of at most 60 characters")
	case r.Region == "" || r.Size == "" || r.Image == "":
		return r, invalidf("choose the region, the size and the image")
	case r.Metric != "cpu" && r.Metric != "memory":
		return r, invalidf("a rule watches the processor or the memory")
	case r.Above < 10 || r.Above > 99 || r.Below < 1 || r.Below > r.Above-10:
		return r, invalidf("the lower limit has to be at least 10 below the upper one, or machines come and go")
	case r.Minutes < 1 || r.Minutes > 240:
		return r, invalidf("wait 1 to 240 minutes")
	case r.Max < 1 || r.Max > 20:
		return r, invalidf("a rule makes 1 to 20 machines")
	case r.Service != "" && (r.Port < 1 || r.Port > 65535):
		return r, invalidf("name the port the service reaches the machines on")
	case strings.ContainsAny(r.SSHKey, "\r\n"):
		return r, invalidf("the SSH key is one line")
	}
	for _, m := range r.Machines {
		if _, err := s.host.Machine(m); err != nil {
			return r, invalidf("one of the machines is not there any more")
		}
	}
	err := s.change(func(st *state) error {
		if r.ID == "" {
			r.ID, r.Out, r.Problem = fmt.Sprintf("%08x", rand.Uint32()), []Spare{}, ""
			st.Rules = append(st.Rules, r)
			return nil
		}
		i := slices.IndexFunc(st.Rules, func(x Rule) bool { return x.ID == r.ID })
		if i < 0 {
			return missingf("there is no such rule")
		}
		old := st.Rules[i]
		if len(old.Out) > 0 && (old.Account != r.Account || old.Service != r.Service || old.Port != r.Port) {
			return busyf("machines of this rule run in the cloud: the account and the service stay until they are gone")
		}
		r.Out, r.Problem = old.Out, ""
		st.Rules[i] = r
		return nil
	})
	s.mu.Lock()
	delete(s.paused, r.ID)
	delete(s.since, r.ID)
	s.mu.Unlock()
	return r, err
}

// DeleteRule deletes its machines, then the rule.
func (s *Service) DeleteRule(ctx context.Context, id string, report func(string)) error {
	free, err := s.hold(id, "delete")
	if err != nil {
		return err
	}
	defer free()
	if err := s.changeRule(id, func(r *Rule) { r.On = false }); err != nil {
		return err
	}
	for {
		r, err := s.rule(id)
		if err != nil {
			return err
		}
		if len(r.Out) == 0 {
			break
		}
		if err := s.shrink(ctx, r, report); err != nil {
			return err
		}
	}
	return s.change(func(st *state) error {
		st.Rules = slices.DeleteFunc(st.Rules, func(r Rule) bool { return r.ID == id })
		return nil
	})
}

// Look does what a rule asks for now: at most one machine more or less.
func (s *Service) Look(ctx context.Context, id string) {
	free, err := s.hold(id, "machines")
	if err != nil {
		return
	}
	defer free()
	r, err := s.rule(id)
	if err != nil {
		return
	}
	s.mu.Lock()
	wait := s.now().Before(s.paused[id])
	s.mu.Unlock()
	if wait {
		return
	}
	step := s.decide(r)
	switch {
	case step > 0:
		err = s.grow(ctx, r)
	case step < 0:
		err = s.shrink(ctx, r, func(string) {})
	default:
		return
	}
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	if err != nil {
		s.paused[id] = s.now().Add(pause)
	}
	s.mu.Unlock()
	text := ""
	if err != nil {
		text = err.Error()
		s.log.Warn("extra machines in the cloud", "rule", r.Name, "err", err)
		if r.Problem == "" {
			s.host.Notice("Extra machines in the cloud: "+r.Name, text)
		}
	}
	_ = s.changeRule(id, func(x *Rule) { x.Problem = text })
}

// decide: +1 one more, -1 one less. What is half made or half deleted goes first, and a rule
// that is switched off lets its machines go.
func (s *Service) decide(r Rule) int {
	if slices.ContainsFunc(r.Out, func(m Spare) bool { return m.ID == "" || m.Going }) || !r.On && len(r.Out) > 0 {
		return -1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now, ok := s.measure(r)
	side := 0
	if ok && r.On && now > float64(r.Above) && len(r.Out) < r.Max {
		side = 1
	} else if ok && r.On && now < float64(r.Below) && len(r.Out) > 0 {
		side = -1
	}
	key := r.ID + map[int]string{1: "+", -1: "-"}[side]
	for _, other := range []string{r.ID + "+", r.ID + "-"} {
		if other != key {
			delete(s.since, other)
		}
	}
	if side == 0 {
		return 0
	}
	if s.since[key].IsZero() {
		s.since[key] = s.now()
	}
	if s.now().Sub(s.since[key]) < time.Duration(r.Minutes)*time.Minute {
		return 0
	}
	delete(s.since, key) // the next one waits its time again
	return side
}

func (s *Service) grow(ctx context.Context, r Rule) error {
	c, err := s.account(r.Account)
	if err != nil {
		return err
	}
	api, err := s.api.open(c)
	if err != nil {
		return err
	}
	defer api.Close()
	defer s.host.Changed(r.Account)
	n := clouds.New{Name: cloudName(r.Name, fmt.Sprintf("%06x", rand.Uint32()&0xffffff)), Region: r.Region, Size: r.Size, Image: r.Image, Network: r.Network, SSHKey: r.SSHKey, Start: true}
	offer, err := s.offer(ctx, api, c, &n)
	if err != nil {
		return err
	}
	m := Spare{Name: n.Name, Made: s.now().UTC(), Currency: offer.Currency}
	i := slices.IndexFunc(offer.Sizes, func(x clouds.Size) bool { return x.Name == r.Size })
	if i < 0 {
		return busyf("the cloud does not offer the size %s there any more", r.Size)
	}
	m.Monthly = offer.Sizes[i].Monthly
	if offer.Disk {
		n.DiskGiB = max(20, offer.MinDisk)
		if strings.HasPrefix(n.Image, "ami-") || strings.HasPrefix(n.Image, "/subscriptions/") {
			n.DiskGiB = 0 // as large as the image says
		}
	}
	// Written down first: whatever happens now, its name is known.
	if err := s.changeRule(r.ID, func(x *Rule) { x.Out = append(x.Out, m) }); err != nil {
		return err
	}
	set := func() error {
		return s.changeRule(r.ID, func(x *Rule) {
			for i := range x.Out {
				if x.Out[i].Name == m.Name {
					x.Out[i] = m
				}
			}
		})
	}
	s.host.Notice("Extra machine in the cloud", fmt.Sprintf("%s: %s is made in %s, because there is too much to do here.", r.Name, m.Name, r.Account))
	m.ID, err = api.Create(ctx, n, func(string) {})
	if m.ID == "" {
		if ctx.Err() != nil {
			return ctx.Err() // it may be there: the next look searches for its name
		}
		return errors.Join(err, s.changeRule(r.ID, func(x *Rule) {
			x.Out = slices.DeleteFunc(x.Out, func(y Spare) bool { return y.Name == m.Name })
		}))
	}
	if err = errors.Join(err, set()); err != nil {
		return err
	}
	if m.Address = s.address(ctx, api, m.ID); r.Service == "" {
		return set()
	}
	if m.Address == "" {
		return errors.Join(set(), busyf("%s has no address, so it gets no work", m.Name))
	}
	if r.Port != 22 {
		err = api.Allow(ctx, m.ID, clouds.Rule{Protocol: "tcp", Ports: fmt.Sprint(r.Port), Source: "0.0.0.0/0"})
	}
	if err == nil {
		m.In = true // before it is so, or a stop now would leave the address in the service
		if err = set(); err == nil {
			err = s.host.Join(ctx, r.Service, m.Address, r.Port, true)
		}
	}
	return errors.Join(err, set())
}

// shrink deletes one machine: one that is half gone, else the newest.
func (s *Service) shrink(ctx context.Context, r Rule, report func(string)) error {
	i := slices.IndexFunc(r.Out, func(m Spare) bool { return m.ID == "" || m.Going })
	if i < 0 {
		i = len(r.Out) - 1
	}
	m := r.Out[i]
	if err := s.changeRule(r.ID, func(x *Rule) {
		for i := range x.Out {
			if x.Out[i].Name == m.Name {
				x.Out[i].Going = true
			}
		}
	}); err != nil {
		return err
	}
	if m.In {
		report("Taking " + m.Name + " out of the service…")
		if err := s.host.Join(ctx, r.Service, m.Address, r.Port, false); err != nil {
			return err
		}
	}
	if err := s.erase(ctx, r.Account, m, report); err != nil {
		return err
	}
	return s.changeRule(r.ID, func(x *Rule) {
		x.Out = slices.DeleteFunc(x.Out, func(y Spare) bool { return y.Name == m.Name })
	})
}
