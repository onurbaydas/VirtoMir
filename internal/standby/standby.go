// Package standby uses a cloud account as the second site: copies of machines that lie ready
// there and are started when this host is gone, and extra machines that are made while the host
// has too much to do. Both spend money, so both do only what an admin wrote down, never touch a
// machine they did not make, and say what they did.
package standby

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

var (
	// ErrInvalid: entered wrongly (422).
	ErrInvalid = errors.New("invalid")
	// ErrNotFound: no such thing.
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
func missingf(format string, a ...any) error { return problem{ErrNotFound, fmt.Sprintf(format, a...)} }

// Copy of a machine in the cloud.
type Copy struct {
	imports.Made
	// Taken is the moment the copy shows.
	Taken time.Time `json:"taken"`
}

// Spare is a machine made in the cloud.
type Spare struct {
	// ID as the cloud calls it; "" while it is being made.
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Address string    `json:"address,omitempty"`
	Made    time.Time `json:"made"`
	Monthly float64   `json:"monthly,omitempty"`
	// Currency of Monthly.
	Currency string `json:"currency,omitempty"`
	// In: the service sends it work.
	In bool `json:"in,omitempty"`
	// Going: it is being taken away.
	Going bool `json:"going,omitempty"`
}

// Plan keeps copies of one machine in a cloud.
type Plan struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	Account string `json:"account"`
	// Hours between two copies, and how many of them stay.
	Hours int `json:"hours"`
	Keep  int `json:"keep"`
	// Ports are let in from everywhere when it is started there ("80,443"); SSH always is.
	Ports string `json:"ports"`
	// Size in the cloud; "": the cheapest that is large enough.
	Size string `json:"size"`

	VCPUs     int    `json:"vcpus"`
	MemoryMiB uint64 `json:"memoryMiB"`
	Arch      string `json:"arch"`
	Copies    []Copy `json:"copies"`
	// Tried is when a copy was last begun, Problem why it failed.
	Tried   time.Time `json:"tried,omitzero"`
	Problem string    `json:"problem,omitempty"`
	// Started is the machine that runs there now. Until it is deleted no copies are made: they
	// would push out the one it was started from.
	Started *Spare `json:"started,omitempty"`
}

type state struct {
	Plans []Plan `json:"plans"`
	Rules []Rule `json:"rules"`
}

func check(s *state) error {
	if s.Plans == nil {
		s.Plans = []Plan{}
	}
	if s.Rules == nil {
		s.Rules = []Rule{}
	}
	return nil
}

// Machine of this host.
type Machine struct {
	UUID, Name, Arch string
	VCPUs            int
	MemoryMiB        uint64
}

// Load of the host or of some machines, in percent.
type Load struct{ CPU, Memory float64 }

// Host is what the service needs from the rest of VirtoMir.
type Host interface {
	Machine(uuid string) (Machine, error)
	// Read opens a machine's disks at one moment.
	Read(ctx context.Context, uuid string, f func(imports.Outgoing) error) error
	Account(name string) (imports.Cloud, bool)
	// Load of these machines together, or of the host when there are none.
	Load(machines []string) (Load, bool)
	// Join adds an address to a service or takes it away.
	Join(ctx context.Context, service, address string, port int, in bool) error
	// Changed is called after machines of an account changed.
	Changed(account string)
	// Notice tells the admins.
	Notice(subject, message string)
}

// copyAPI is replaced in tests.
type copyAPI struct {
	make    func(ctx context.Context, c imports.Cloud, m imports.Outgoing, before map[string]*imports.Known, report func(string)) (imports.Made, error)
	discard func(ctx context.Context, c imports.Cloud, m imports.Made) error
	open    func(c imports.Cloud) (clouds.Provider, error)
}

// Service keeps the plans and rules of one host.
type Service struct {
	host Host
	log  *slog.Logger
	dir  string
	doc  *shared.Doc[state]
	api  copyAPI
	now  func() time.Time
	// poll is how often a new machine in the cloud is asked after.
	poll time.Duration

	copying sync.Mutex // one copy at a time: a line has one width
	mu      sync.Mutex
	busy    map[string]string // what is being done with a plan
	since   map[string]time.Time
	paused  map[string]time.Time
}

// Open loads what is kept in dir ("" keeps nothing); usable when err is not nil.
func Open(dir string, host Host, log *slog.Logger) (*Service, error) {
	s := &Service{host: host, log: log, dir: dir, api: copyAPI{imports.ExportMade, imports.Discard, clouds.Open}, now: time.Now, poll: 5 * time.Second,
		busy: map[string]string{}, since: map[string]time.Time{}, paused: map[string]time.Time{}}
	file := ""
	if dir != "" {
		file = filepath.Join(dir, "standby.json")
	}
	var err error
	if s.doc, err = shared.Open("cloud standby", file, check); s.doc == nil {
		s.doc, _ = shared.Open("cloud standby", "", check)
	}
	return s, err
}

// RunCopies makes copies when they are due.
func (s *Service) RunCopies(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		for _, p := range s.doc.Get().Plans {
			if s.due(p) && ctx.Err() == nil {
				if err := s.CopyNow(ctx, p.Machine, func(string) {}); err != nil && !errors.Is(err, ErrBusy) {
					s.log.Warn("copy to the cloud", "machine", p.Name, "err", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// due: the hours count from the last try, so that a copy that fails is not sent all day.
func (s *Service) due(p Plan) bool {
	wait := time.Duration(p.Hours) * time.Hour
	if p.Problem != "" {
		wait = min(wait, 6*time.Hour)
	}
	return p.Started == nil && s.now().Sub(p.Tried) >= wait
}

func (s *Service) change(fn func(*state) error) error {
	_, err := s.doc.Change(fn)
	return err
}

func (s *Service) plan(uuid string, fn func(*Plan) error) error {
	return s.change(func(st *state) error {
		i := slices.IndexFunc(st.Plans, func(p Plan) bool { return strings.EqualFold(p.Machine, uuid) })
		if i < 0 {
			return missingf("there is no plan for this machine")
		}
		return fn(&st.Plans[i])
	})
}

// Plan of a machine.
func (s *Service) Plan(uuid string) (p Plan, err error) {
	for _, x := range s.doc.Get().Plans {
		if strings.EqualFold(x.Machine, uuid) {
			return x, nil
		}
	}
	return p, missingf("there is no plan for this machine")
}

// PlanInfo is a plan and what is being done with it.
type PlanInfo struct {
	Plan
	Busy string    `json:"busy,omitempty"`
	Next time.Time `json:"next,omitzero"`
}

// Plans of this host.
func (s *Service) Plans() []PlanInfo {
	out := []PlanInfo{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.doc.Get().Plans {
		x := PlanInfo{Plan: p, Busy: s.busy[p.Machine]}
		if p.Started == nil {
			x.Next = p.Tried.Add(time.Duration(p.Hours) * time.Hour)
		}
		if x.Copies == nil {
			x.Copies = []Copy{}
		}
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b PlanInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}

var portsRE = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?(,\d{1,5}(-\d{1,5})?)*$`)

func checkPorts(s string) (string, error) {
	s = strings.ReplaceAll(s, " ", "")
	if s == "" {
		return s, nil
	}
	if !portsRE.MatchString(s) {
		return s, invalidf("write ports like 80,443 or 8000-8100")
	}
	for p := range strings.SplitSeq(s, ",") {
		r := clouds.Rule{Protocol: "tcp", Ports: p, Source: "0.0.0.0/0"}
		if err := r.Check(); err != nil {
			return s, invalidf("%v", err)
		}
	}
	return s, nil
}

func (s *Service) account(name string) (imports.Cloud, error) {
	c, ok := s.host.Account(name)
	if !ok {
		return c, invalidf("choose a cloud account")
	}
	return c, nil
}

// SavePlan adds or changes the plan of a machine. Its copies stay, and with them the account.
func (s *Service) SavePlan(p Plan) error {
	m, err := s.host.Machine(p.Machine)
	if err != nil {
		return err
	}
	c, err := s.account(p.Account)
	if err != nil {
		return err
	}
	if !c.Copies() {
		return invalidf("machines can be copied to AWS, Azure, Google Cloud and Oracle Cloud; Google and Oracle need a bucket in the account's settings")
	}
	if p.Hours < 1 || p.Hours > 24*31 {
		return invalidf("between 1 hour and 31 days lie between two copies")
	}
	if p.Keep < 1 || p.Keep > 30 {
		return invalidf("1 to 30 copies are kept")
	}
	if p.Ports, err = checkPorts(p.Ports); err != nil {
		return err
	}
	return s.change(func(st *state) error {
		i := slices.IndexFunc(st.Plans, func(x Plan) bool { return strings.EqualFold(x.Machine, m.UUID) })
		if i < 0 {
			st.Plans = append(st.Plans, Plan{Machine: m.UUID, Copies: []Copy{}})
			i = len(st.Plans) - 1
		}
		x := &st.Plans[i]
		if x.Account != "" && x.Account != p.Account && (len(x.Copies) > 0 || x.Started != nil) {
			return busyf("there are copies in %s: delete the plan with its copies first", x.Account)
		}
		x.Name, x.Arch, x.VCPUs, x.MemoryMiB = m.Name, m.Arch, m.VCPUs, m.MemoryMiB
		x.Account, x.Hours, x.Keep, x.Ports, x.Size = p.Account, p.Hours, p.Keep, p.Ports, strings.TrimSpace(p.Size)
		return nil
	})
}

// hold keeps others away from a plan while something is done with it.
func (s *Service) hold(uuid, what string) (free func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[uuid] != "" {
		return nil, busyf("this machine's plan is busy: %s", s.busy[uuid])
	}
	s.busy[uuid] = what
	return func() {
		s.mu.Lock()
		delete(s.busy, uuid)
		s.mu.Unlock()
	}, nil
}

// CopyNow sends a copy and deletes those that are too many.
func (s *Service) CopyNow(ctx context.Context, uuid string, report func(string)) error {
	p, err := s.Plan(uuid)
	if err != nil {
		return err
	}
	if p.Started != nil {
		return busyf("%s runs in the cloud now; no copies are made until that machine is deleted", p.Name)
	}
	free, err := s.hold(p.Machine, "copy")
	if err != nil {
		return err
	}
	defer free()
	s.copying.Lock()
	defer s.copying.Unlock()
	began := s.now().UTC()
	if err := s.plan(p.Machine, func(x *Plan) error { x.Tried = began; return nil }); err != nil {
		return err
	}
	err = s.copy(ctx, p, began, report)
	if ctx.Err() != nil { // VirtoMir stops: try again soon
		_ = s.plan(p.Machine, func(x *Plan) error { x.Tried = p.Tried; return nil })
		return ctx.Err()
	}
	old := p.Problem
	_ = s.plan(p.Machine, func(x *Plan) error {
		if x.Problem = ""; err != nil {
			x.Problem = err.Error()
		}
		return nil
	})
	if err != nil && old == "" {
		s.host.Notice("No copy of "+p.Name+" in the cloud", "The copy of "+p.Name+" to "+p.Account+" failed: "+err.Error())
	}
	return err
}

func (s *Service) copy(ctx context.Context, p Plan, began time.Time, report func(string)) error {
	c, err := s.account(p.Account)
	if err != nil {
		return err
	}
	m, err := s.host.Machine(p.Machine)
	if err != nil {
		return err
	}
	var made imports.Made
	err = s.host.Read(ctx, p.Machine, func(o imports.Outgoing) (err error) {
		made, err = s.api.make(ctx, c, o, s.known(p), report)
		return err
	})
	if len(made.Parts) > 0 { // also when reading ended badly: what was made has to be deletable
		if serr := s.plan(p.Machine, func(x *Plan) error {
			x.Name, x.Arch, x.VCPUs, x.MemoryMiB = m.Name, m.Arch, m.VCPUs, m.MemoryMiB
			if err == nil {
				x.Copies = append(x.Copies, Copy{Made: made, Taken: began})
			}
			return nil
		}); serr != nil || err != nil {
			return errors.Join(err, serr, s.api.discard(context.WithoutCancel(ctx), c, made))
		}
	}
	if err != nil {
		return err
	}
	s.remember(p.Machine, made.Known)
	// The newest was made, so the oldest may go.
	p, err = s.Plan(p.Machine)
	for err == nil && len(p.Copies) > p.Keep {
		report("Deleting the oldest copy…")
		if err = s.drop(ctx, c, p.Machine, p.Copies[0]); err == nil {
			p, err = s.Plan(p.Machine)
		}
	}
	return err
}

// drop deletes a copy in the cloud, then here.
func (s *Service) drop(ctx context.Context, c imports.Cloud, uuid string, old Copy) error {
	if err := s.api.discard(ctx, c, old.Made); err != nil {
		return fmt.Errorf("delete the copy of %s: %w", old.Taken.Format(time.DateTime), err)
	}
	return s.plan(uuid, func(x *Plan) error {
		x.Copies = slices.DeleteFunc(x.Copies, func(y Copy) bool { return y.Image == old.Image })
		return nil
	})
}

// DeletePlan ends a plan and deletes its copies.
func (s *Service) DeletePlan(ctx context.Context, uuid string, report func(string)) error {
	p, err := s.Plan(uuid)
	if err != nil {
		return err
	}
	if p.Started != nil {
		return busyf("%s runs in the cloud now; delete that machine first", p.Name)
	}
	free, err := s.hold(p.Machine, "delete")
	if err != nil {
		return err
	}
	defer free()
	if len(p.Copies) > 0 {
		c, err := s.account(p.Account)
		if err != nil {
			return err
		}
		for _, x := range p.Copies {
			report("Deleting the copy of " + x.Taken.Local().Format(time.DateTime) + "…")
			if err := s.drop(ctx, c, p.Machine, x); err != nil {
				return err
			}
		}
	}
	s.remember(p.Machine, nil)
	return s.change(func(st *state) error {
		st.Plans = slices.DeleteFunc(st.Plans, func(x Plan) bool { return x.Machine == p.Machine })
		return nil
	})
}

// Uses tells whether copies or machines in an account hang on it.
func (s *Service) Uses(account string) bool {
	st := s.doc.Get()
	return slices.ContainsFunc(st.Plans, func(p Plan) bool { return p.Account == account }) || slices.ContainsFunc(st.Rules, func(r Rule) bool { return r.Account == account })
}
