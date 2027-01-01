package instant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/dr"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Plan is a proof that is run by hand or regularly: machines whose newest backups are started
// together, in this order, in networks that lead nowhere.
type Plan struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Enabled  bool      `json:"enabled"` // runs by itself
	Every    string    `json:"every"`   // monthly or weekly
	Day      int       `json:"day"`     // monthly: 1 to 28
	Weekday  int       `json:"weekday"` // weekly: 0 = Sunday
	At       string    `json:"at"`      // HH:MM, local time
	Machines []Machine `json:"machines"`
	// Recovery takes the machines and their order from this recovery plan; Machines then only
	// brings the checks.
	Recovery string `json:"recovery,omitempty"`
	// BootMinutes and CheckMinutes are how long a system and its services get to come up.
	BootMinutes  int        `json:"bootMinutes"`
	CheckMinutes int        `json:"checkMinutes"`
	LastRun      *time.Time `json:"lastRun,omitempty"`
	NextRun      *time.Time `json:"nextRun,omitempty"` // computed
	Since        time.Time  `json:"since"`             // when it was turned on: nothing before is due
}

// Machine is one machine of a plan.
type Machine struct {
	UUID   string  `json:"uuid"`
	Name   string  `json:"name"`
	Checks []Check `json:"checks"`
	// Wait is how long to wait before it is started.
	Wait int `json:"wait,omitempty"`
}

// Results of a machine in a proof.
const (
	Passed  = "passed"
	Failed  = "failed"
	Unclear = "unclear" // it ran, but nobody inside could say more
)

// Proof is one run.
type Proof struct {
	ID       string        `json:"id"`
	Plan     string        `json:"plan,omitempty"`
	Name     string        `json:"name"`
	By       string        `json:"by"`
	Started  time.Time     `json:"started"`
	Finished time.Time     `json:"finished"`
	Result   string        `json:"result"` // the worst of its machines
	Machines []ProvenGuest `json:"machines"`
}

// ProvenGuest is how one machine did.
type ProvenGuest struct {
	UUID       string        `json:"uuid"`
	Name       string        `json:"name"`
	Backup     string        `json:"backup"`
	BackupTime time.Time     `json:"backupTime"`
	Result     string        `json:"result"`
	Reason     string        `json:"reason"`
	OS         string        `json:"os,omitempty"`
	ReadySec   float64       `json:"readySec"` // until it ran
	BootSec    float64       `json:"bootSec"`  // until its system answered
	Checks     []CheckResult `json:"checks"`
	Screen     bool          `json:"screen"` // there is a picture
}

const (
	keepProofs = 100
	quietTime  = 2 * time.Minute // a machine without an agent has to run this long
)

func (p *Plan) check() error {
	p.Name = strings.TrimSpace(p.Name)
	switch {
	case p.Name == "" || len(p.Name) > 100:
		return inputf("Give the proof a name of up to 100 characters.")
	case p.Every != "monthly" && p.Every != "weekly":
		return inputf("It runs monthly or weekly.")
	case p.Every == "monthly" && (p.Day < 1 || p.Day > 28):
		return inputf("The day is 1 to 28: every month has those.")
	case p.Weekday < 0 || p.Weekday > 6:
		return inputf("The weekday is 0 (Sunday) to 6.")
	case len(p.Machines) == 0 && p.Recovery == "":
		return inputf("Pick at least one machine.")
	case len(p.Machines) > 50:
		return inputf("A proof has at most 50 machines.")
	}
	if _, err := time.Parse("15:04", p.At); err != nil {
		return inputf("The time looks like 03:30.")
	}
	p.BootMinutes, p.CheckMinutes = cmp.Or(p.BootMinutes, 10), cmp.Or(p.CheckMinutes, 5)
	if p.BootMinutes < 1 || p.BootMinutes > 60 || p.CheckMinutes < 1 || p.CheckMinutes > 60 {
		return inputf("Give the machines 1 to 60 minutes.")
	}
	seen := map[string]bool{}
	for i := range p.Machines {
		m := &p.Machines[i]
		if m.UUID == "" || seen[m.UUID] {
			return inputf("Every machine once, please.")
		}
		seen[m.UUID] = true
		if m.Wait < 0 || m.Wait > 3600 {
			return inputf("Wait at most an hour between machines.")
		}
		if len(m.Checks) > 20 {
			return inputf("At most 20 checks for a machine.")
		}
		for j := range m.Checks {
			if err := m.Checks[j].check(); err != nil {
				return err
			}
		}
	}
	return nil
}

// next is the first run after t.
func (p Plan) next(t time.Time) time.Time {
	at, _ := time.Parse("15:04", p.At)
	if p.Every == "monthly" {
		n := time.Date(t.Year(), t.Month(), p.Day, at.Hour(), at.Minute(), 0, 0, t.Location())
		if !n.After(t) {
			n = time.Date(t.Year(), t.Month()+1, p.Day, at.Hour(), at.Minute(), 0, 0, t.Location())
		}
		return n
	}
	n := time.Date(t.Year(), t.Month(), t.Day(), at.Hour(), at.Minute(), 0, 0, t.Location())
	for !n.After(t) || int(n.Weekday()) != p.Weekday {
		n = n.AddDate(0, 0, 1)
	}
	return n
}

func (p Plan) due(now time.Time) bool {
	from := p.Since
	if p.LastRun != nil && p.LastRun.After(from) {
		from = *p.LastRun
	}
	return p.Enabled && !p.next(from.In(now.Location())).After(now)
}

// Plans lists the plans with their next run.
func (s *Service) Plans() []Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Plan{}
	for _, p := range s.st.Plans {
		if p.Enabled {
			n := p.next(s.now())
			p.NextRun = &n
		}
		out = append(out, p)
	}
	return out
}

// PutPlan creates a plan (without ID) or replaces one.
func (s *Service) PutPlan(p Plan) (Plan, error) {
	if err := p.check(); err != nil {
		return p, err
	}
	p.NextRun, p.LastRun, p.Since = nil, nil, s.now()
	found := p.ID == ""
	err := s.change(func(st *state) {
		if p.ID == "" {
			p.ID = newID()
			st.Plans = append(st.Plans, p)
			return
		}
		for i := range st.Plans {
			if st.Plans[i].ID == p.ID {
				p.LastRun, found = st.Plans[i].LastRun, true
				st.Plans[i] = p
			}
		}
	})
	if !found {
		return p, fmt.Errorf("%w: no such proof plan", ErrNotFound)
	}
	return p, err
}

// DeletePlan removes a plan; its results stay.
func (s *Service) DeletePlan(id string) error {
	n := 0
	err := s.change(func(st *state) {
		n = len(st.Plans)
		st.Plans = slices.DeleteFunc(st.Plans, func(p Plan) bool { return p.ID == id })
		n -= len(st.Plans)
	})
	if n == 0 {
		return fmt.Errorf("%w: no such proof plan", ErrNotFound)
	}
	return err
}

// Proofs lists the results, newest first.
func (s *Service) Proofs() []Proof {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Proof{}, s.st.Proofs...)
}

// Proof finds one.
func (s *Service) Proof(id string) (Proof, error) {
	for _, p := range s.Proofs() {
		if p.ID == id {
			return p, nil
		}
	}
	return Proof{}, fmt.Errorf("%w: no such proof", ErrNotFound)
}

// Screen is the picture of machine n of a proof.
func (s *Service) Screen(id string, n int) ([]byte, error) {
	p, err := s.Proof(id)
	if err != nil {
		return nil, err
	}
	if n < 0 || n >= len(p.Machines) || !p.Machines[n].Screen {
		return nil, fmt.Errorf("%w: there is no picture", ErrNotFound)
	}
	return os.ReadFile(s.screenFile(p.ID, n))
}

func (s *Service) screenFile(proof string, n int) string {
	return filepath.Join(s.o.Dir, "screens", fmt.Sprintf("%s-%d.png", proof, n))
}

func (s *Service) startDue() {
	now := s.now()
	for _, p := range s.Plans() {
		s.mu.Lock()
		busy := s.busy["proof"]
		s.mu.Unlock()
		if busy || !p.due(now) {
			continue
		}
		// Noted first: a run that ends with VirtoMir is not repeated for ever.
		if s.change(func(st *state) {
			for i := range st.Plans {
				if st.Plans[i].ID == p.ID {
					st.Plans[i].LastRun = &now
				}
			}
		}) != nil {
			return
		}
		s.o.Start("proof", "Prove backups: "+p.Name, func(ctx context.Context, report func(string)) (string, error) {
			return s.RunPlan(ctx, p.ID, "schedule", report)
		})
		return // one at a time
	}
}

// RunPlan runs a plan now and answers the ID of its result.
func (s *Service) RunPlan(ctx context.Context, id, by string, report func(string)) (string, error) {
	plans := s.Plans()
	i := slices.IndexFunc(plans, func(p Plan) bool { return p.ID == id })
	if i < 0 {
		return "", fmt.Errorf("%w: no such proof plan", ErrNotFound)
	}
	p := plans[i]
	if p.Recovery != "" {
		ms, err := s.recoveryMachines(p)
		if err != nil {
			return "", err
		}
		p.Machines = ms
	}
	return s.prove(ctx, p, "", by, report)
}

// ProveBackup proves one backup, with the checks a plan has for its machine if there is one.
func (s *Service) ProveBackup(ctx context.Context, backup, by string, report func(string)) (string, error) {
	list, err := s.o.Host.ListBackups(s.dir(), "")
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(list, func(b virt.Backup) bool { return b.ID == backup })
	if i < 0 {
		return "", fmt.Errorf("%w: no backup %s", ErrNotFound, backup)
	}
	m := Machine{UUID: list[i].DomainUUID, Name: list[i].Domain}
	for _, p := range s.Plans() {
		for _, x := range p.Machines {
			if x.UUID == m.UUID {
				m.Checks = x.Checks
			}
		}
	}
	return s.prove(ctx, Plan{Name: m.Name, Machines: []Machine{m}, BootMinutes: 10, CheckMinutes: 5}, backup, by, report)
}

// recoveryMachines is the order of a recovery plan with this plan's checks.
func (s *Service) recoveryMachines(p Plan) ([]Machine, error) {
	if s.o.Recovery == nil {
		return nil, inputf("Recovery plans are not available on this host.")
	}
	for _, r := range s.o.Recovery() {
		if r.ID != p.Recovery {
			continue
		}
		groups := slices.Clone(r.BootGroups)
		slices.SortStableFunc(groups, func(a, b dr.BootGroup) int { return a.Order - b.Order })
		var out []Machine
		for _, g := range groups {
			for i, vm := range g.VMs {
				m := Machine{UUID: vm.VMUUID, Name: vm.SourceName}
				if i == 0 && len(out) > 0 {
					m.Wait = min(max(g.DelaySeconds, 0), 3600)
				}
				for _, x := range p.Machines {
					if x.UUID == m.UUID {
						m.Checks = x.Checks
					}
				}
				out = append(out, m)
			}
		}
		if len(out) == 0 {
			return nil, inputf("The recovery plan %s has no machines.", r.Name)
		}
		return out, nil
	}
	return nil, inputf("The recovery plan of this proof no longer exists. Edit the proof.")
}

// prove starts the newest backup of every machine (or backup only), asks each how it does, and
// takes everything down again. Its error says what failed; the result is kept either way.
func (s *Service) prove(ctx context.Context, p Plan, backup, by string, report func(string)) (string, error) {
	done, err := s.claim("proof")
	if err != nil {
		return "", inputf("Another proof is running. Try again when it is done.")
	}
	defer done()
	r := Proof{ID: newID(), Plan: p.ID, Name: p.Name, By: by, Started: s.now().UTC(), Machines: []ProvenGuest{}}
	nets := map[string]string{}
	var ids []string
	defer func() {
		for _, id := range ids {
			if err := s.Discard(id); err != nil && !errors.Is(err, ErrNotFound) {
				s.o.Log.Warn("a proof's machine stays for now", "err", err)
			}
		}
		s.dropNetworks()
	}()
	for i, m := range p.Machines {
		if err := sleep(ctx, time.Duration(m.Wait)*time.Second); err != nil {
			return "", err
		}
		step := func(msg string) { report(fmt.Sprintf("%s (%d of %d): %s", m.Name, i+1, len(p.Machines), msg)) }
		g, id := s.proveOne(ctx, p, m, backup, r.ID, i, nets, by, step)
		if id != "" {
			ids = append(ids, id)
		}
		if ctx.Err() != nil {
			return "", ctx.Err() // VirtoMir is stopping: this says nothing about the backup
		}
		r.Machines = append(r.Machines, g)
	}
	r.Finished, r.Result = s.now().UTC(), Passed
	var bad []string
	for _, g := range r.Machines {
		switch g.Result {
		case Failed:
			r.Result, bad = Failed, append(bad, g.Name+": "+g.Reason)
		case Unclear:
			if r.Result == Passed {
				r.Result = Unclear
			}
		}
		if s.o.OnProof != nil && g.Result != Unclear {
			var err error
			if g.Result == Failed {
				err = errors.New(g.Reason)
			}
			s.o.OnProof(g.UUID, g.Name, err)
		}
	}
	if err := s.change(func(st *state) {
		st.Proofs = slices.Insert(st.Proofs, 0, r)
		for len(st.Proofs) > keepProofs {
			old := st.Proofs[len(st.Proofs)-1]
			for n := range old.Machines {
				_ = os.Remove(s.screenFile(old.ID, n))
			}
			st.Proofs = st.Proofs[:len(st.Proofs)-1]
		}
	}); err != nil {
		return r.ID, err
	}
	if len(bad) > 0 {
		return r.ID, errors.New(strings.Join(bad, "; "))
	}
	return r.ID, nil
}

// proveOne starts one machine and asks it; session is what has to be taken down later.
func (s *Service) proveOne(ctx context.Context, p Plan, m Machine, backup, proof string, n int, nets map[string]string, by string, step func(string)) (g ProvenGuest, session string) {
	g = ProvenGuest{UUID: m.UUID, Name: m.Name, Result: Failed, Checks: []CheckResult{}}
	b, err := s.newest(m.UUID, backup)
	if err != nil {
		g.Reason = err.Error()
		return g, ""
	}
	g.Name, g.Backup, g.BackupTime = b.Domain, b.ID, b.Created
	own, err := s.o.Host.InstantNetworks(s.dir(), b.ID)
	if err != nil {
		g.Reason = err.Error()
		return g, ""
	}
	for _, n := range own {
		if nets[n] != "" {
			continue
		}
		name := fmt.Sprintf("%s%s-%d", virt.IsolatedPrefix, proof, len(nets)+1)
		// Written down first, so a crash leaves no network behind.
		err := s.change(func(st *state) { st.Networks = append(st.Networks, name) })
		if err == nil {
			err = s.o.Host.CreateIsolatedNetwork(name)
		}
		if err != nil {
			g.Reason = "the isolated network could not be made: " + err.Error()
			return g, ""
		}
		nets[n] = name
	}
	step("starting from the backup…")
	x, err := s.start(ctx, virt.InstantSpec{Backup: b.ID, Name: proofName(b.Domain, proof), Network: virt.InstantIsolated, Networks: nets, Throwaway: true}, forProof, by, step)
	if err != nil {
		g.Reason = "it does not start: " + err.Error()
		return g, ""
	}
	g.ReadySec = x.ReadySec
	s.ask(ctx, p, m, x, &g, step)
	if raw, err := s.o.Host.Screenshot(x.Machine.UUID); err == nil {
		file := s.screenFile(proof, n)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o750), atomicfile.Write(file, raw, 0o600)); err == nil {
			g.Screen = true
		}
	}
	return g, x.ID
}

// proofName is "proof-<id>-<machine>", within what a machine's name may be.
func proofName(machine, proof string) string {
	n := "proof-" + proof + "-" + machine
	return n[:min(len(n), 64)]
}

// ask waits for the machine's system and runs its checks.
func (s *Service) ask(ctx context.Context, p Plan, m Machine, x Session, g *ProvenGuest, step func(string)) {
	began := s.now()
	for {
		if sleep(ctx, s.every) != nil {
			g.Reason = "the proof was stopped"
			return
		}
		ran := s.now().Sub(began)
		st, err := s.o.Host.InstantState(x.Machine)
		if err != nil {
			g.Reason = err.Error()
			return
		}
		if !st.Running {
			g.Reason = fmt.Sprintf("it stopped by itself after %s", ran.Round(time.Second))
			return
		}
		if st.Agent {
			g.BootSec = ran.Seconds()
			break
		}
		if !st.Channel && ran >= quietTime {
			g.Result, g.Reason = Unclear, fmt.Sprintf("it ran for %s; without a guest agent nobody can tell whether its system came up, look at the picture", ran.Round(time.Second))
			return
		}
		if ran >= time.Duration(p.BootMinutes)*time.Minute {
			if s.o.Host.AgentAnswers(m.UUID) {
				g.Reason = fmt.Sprintf("its system did not answer within %d minutes", p.BootMinutes)
			} else {
				g.Result, g.Reason = Unclear, fmt.Sprintf("it ran for %d minutes; its guest agent does not answer, and neither does the original's, look at the picture", p.BootMinutes)
			}
			return
		}
		step(fmt.Sprintf("waiting for its system (%s)…", ran.Round(time.Second)))
	}
	if info, err := s.o.Host.GuestInfo(x.Machine.UUID); err == nil {
		g.OS = info.OS
	}
	bad, unknown := 0, 0
	end := s.now().Add(time.Duration(p.CheckMinutes) * time.Minute)
	for _, c := range m.Checks {
		step("checking " + c.String() + "…")
		r := s.tryCheck(ctx, x.Machine.UUID, strings.Contains(strings.ToLower(g.OS), "windows"), c, end)
		g.Checks = append(g.Checks, r)
		if r.Unknown {
			unknown++
		} else if !r.OK {
			bad++
		}
	}
	came := fmt.Sprintf("its system came up in %d s", int(g.BootSec))
	switch {
	case bad > 0:
		g.Reason = fmt.Sprintf("%s, but %d of %d checks failed", came, bad, len(m.Checks))
	case unknown > 0:
		g.Result, g.Reason = Unclear, fmt.Sprintf("%s, but %d of %d checks could not be made", came, unknown, len(m.Checks))
	case len(m.Checks) == 0:
		g.Result, g.Reason = Passed, came+"; no services were named to check"
	case len(m.Checks) == 1:
		g.Result, g.Reason = Passed, came+" and its check passed"
	default:
		g.Result, g.Reason = Passed, fmt.Sprintf("%s and all %d checks passed", came, len(m.Checks))
	}
}

func (s *Service) newest(uuid, id string) (virt.Backup, error) {
	list, err := s.o.Host.ListBackups(s.dir(), uuid)
	if err != nil {
		return virt.Backup{}, err
	}
	var best virt.Backup
	for _, b := range list {
		if id != "" && b.ID == id {
			return b, nil
		}
		if id == "" && b.Created.After(best.Created) {
			best = b
		}
	}
	if best.ID == "" {
		return best, inputf("there is no backup of it on this host")
	}
	return best, nil
}

func (s *Service) dropNetworks() {
	s.mu.Lock()
	list := slices.Clone(s.st.Networks)
	s.mu.Unlock()
	if len(list) == 0 {
		return
	}
	gone := map[string]bool{}
	for _, n := range list {
		if err := s.o.Host.DropIsolatedNetwork(n); err != nil {
			s.o.Log.Warn("a proof's network stays for now", "network", n, "err", err)
			continue
		}
		gone[n] = true
	}
	_ = s.change(func(st *state) {
		st.Networks = slices.DeleteFunc(st.Networks, func(n string) bool { return gone[n] })
	})
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
