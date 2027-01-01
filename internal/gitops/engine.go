package gitops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/sealed"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Invalid is an entry that cannot be right, Refused something that is not possible now.
type (
	Invalid struct{ msg string }
	Refused struct{ msg string }
)

func (e *Invalid) Error() string { return e.msg }
func (e *Refused) Error() string { return e.msg }

func invalidf(f string, a ...any) error { return &Invalid{fmt.Sprintf(f, a...)} }
func refusedf(f string, a ...any) error { return &Refused{fmt.Sprintf(f, a...)} }

// ErrNotFound is a source that is not there.
var ErrNotFound = errors.New("no such repository")

// Member is a host of the cluster.
type Member struct {
	ID, Name string
}

// Host runs requests of VirtoMir's own API as by.
type Host interface {
	Members() (self string, all []Member)
	Call(ctx context.Context, by, hostID, method, path string, in, out any) error
	Notice(subject, text string)
}

// Mode says what happens to differences.
type Mode string

const (
	Show Mode = "show" // only shown, and told about once
	Auto Mode = "auto" // machines are made and changed by themselves
)

// Source is a repository.
type Source struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Branch   string `json:"branch"`
	Folder   string `json:"folder"`
	User     string `json:"user"`
	Mode     Mode   `json:"mode"`
	Paused   bool   `json:"paused"`
	Provider string `json:"provider"` // github or gitlab: who calls the webhook
}

// Run is one time something was applied.
type Run struct {
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Commit string    `json:"commit"`
	Lines  []Line    `json:"lines"`
	OK     bool      `json:"ok"`
}

type Line struct {
	Text string `json:"text"`
	Bad  bool   `json:"bad"`
}

// View is a source with what is known about it.
type View struct {
	Source
	HasToken  bool       `json:"hasToken"`
	HasSecret bool       `json:"hasSecret"`
	Owned     int        `json:"owned"`
	Checked   *time.Time `json:"checked,omitempty"`
	Commit    string     `json:"commit"`
	Subject   string     `json:"subject"`
	Error     string     `json:"error"`
	Busy      bool       `json:"busy"`
	Plan      *Plan      `json:"plan,omitempty"`
	Runs      []Run      `json:"runs"`
}

type record struct {
	Source
	Owned map[string]Owned `json:"owned"`
	Runs  []Run            `json:"runs"`
}

type secret struct {
	Token string `json:"token,omitempty"`
	Hook  string `json:"hook,omitempty"`
}

// status is not kept over a restart: the next look tells.
type status struct {
	busy    sync.Mutex // held while the source is looked at or applied
	checked time.Time
	commit  string
	subject string
	files   Files
	err     string
	plan    *Plan
	told    string // the plan people were told about
	failed  string // the plan that failed by itself
	tries   int
	retry   time.Time
	dueAt   time.Time
	working bool
}

const (
	every    = 3 * time.Minute
	keepRuns = 20
)

// Engine looks after the sources.
type Engine struct {
	Host Host
	Git  interface {
		Head(ctx context.Context, r Repo) (string, error)
		Read(ctx context.Context, r Repo) (commit, subject string, files Files, err error)
	}
	Log *slog.Logger
	Now func() time.Time
	// JobPoll is how often a job is asked about.
	JobPoll time.Duration

	mu      sync.Mutex
	path    string
	sources []record
	secrets map[string]secret
	sealed  *sealed.File
	status  map[string]*status
}

// Open reads the sources of the state folder; an error says that a broken file was set aside.
func Open(dir string, h Host, log *slog.Logger) (*Engine, error) {
	e := &Engine{Host: h, Git: Git{Dir: dir}, Log: log, Now: time.Now, JobPoll: 2 * time.Second, path: filepath.Join(dir, "gitops.json"), secrets: map[string]secret{}, status: map[string]*status{}}
	var err1, err2 error
	e.sealed, err1 = sealed.Open(filepath.Join(dir, "gitops.sealed"), &e.secrets)
	if e.secrets == nil {
		e.secrets = map[string]secret{}
	}
	raw, err := os.ReadFile(e.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		err2 = err
	default:
		if err := json.Unmarshal(raw, &e.sources); err != nil {
			e.sources, err2 = nil, atomicfile.Quarantine(e.path, err)
		}
	}
	return e, errors.Join(err1, err2)
}

func (e *Engine) saveLocked() error {
	raw, err := json.MarshalIndent(e.sources, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(e.path, raw, 0o600)
}

func (e *Engine) indexLocked(id string) int {
	return slices.IndexFunc(e.sources, func(r record) bool { return r.ID == id })
}

func (e *Engine) statusLocked(id string) *status {
	st := e.status[id]
	if st == nil {
		st = &status{}
		e.status[id] = st
	}
	return st
}

// change edits a source and saves; when that fails nothing has changed.
func (e *Engine) change(id string, f func(*record) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(id)
	if i < 0 {
		return ErrNotFound
	}
	old := e.sources[i]
	now := old
	now.Owned, now.Runs = maps.Clone(old.Owned), slices.Clone(old.Runs)
	if now.Owned == nil {
		now.Owned = map[string]Owned{}
	}
	if err := f(&now); err != nil {
		return err
	}
	e.sources[i] = now
	if err := e.saveLocked(); err != nil {
		e.sources[i] = old
		return err
	}
	return nil
}

func (e *Engine) viewLocked(r record) View {
	st := e.statusLocked(r.ID)
	v := View{Source: r.Source, HasToken: e.secrets[r.ID].Token != "", HasSecret: e.secrets[r.ID].Hook != "", Owned: len(r.Owned), Commit: st.commit, Subject: st.subject,
		Error: st.err, Busy: st.working, Plan: st.plan, Runs: slices.Clone(r.Runs)}
	if v.Runs == nil {
		v.Runs = []Run{}
	}
	if !st.checked.IsZero() {
		at := st.checked
		v.Checked = &at
	}
	return v
}

func (e *Engine) List() []View {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]View, 0, len(e.sources))
	for _, r := range e.sources {
		out = append(out, e.viewLocked(r))
	}
	return out
}

func (e *Engine) View(id string) (View, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(id)
	if i < 0 {
		return View{}, ErrNotFound
	}
	return e.viewLocked(e.sources[i]), nil
}

// Save adds a source (without an ID) or changes one. token nil leaves the kept one.
func (e *Engine) Save(s Source, token *string) (View, error) {
	s.Name, s.URL, s.Branch, s.Folder = strings.TrimSpace(s.Name), strings.TrimSpace(s.URL), orStr(strings.TrimSpace(s.Branch), "main"), strings.Trim(strings.TrimSpace(s.Folder), "/")
	s.Mode, s.Provider = Mode(orStr(string(s.Mode), string(Show))), orStr(s.Provider, "github")
	if s.Name == "" {
		s.Name = strings.TrimSuffix(s.URL[strings.LastIndex(s.URL, "/")+1:], ".git")
	}
	if len(s.Name) > 100 {
		return View{}, invalidf("the name is too long")
	}
	if s.Mode != Show && s.Mode != Auto {
		return View{}, invalidf("the mode is show or auto")
	}
	if s.Provider != "github" && s.Provider != "gitlab" {
		return View{}, invalidf("the webhook comes from github or gitlab")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(s.ID)
	if s.ID != "" && i < 0 {
		return View{}, ErrNotFound
	}
	kept := e.secrets[s.ID]
	sec := kept
	if token != nil {
		sec.Token = strings.TrimSpace(*token)
	} else if i >= 0 && e.sources[i].URL != s.URL && sec.Token != "" {
		return View{}, invalidf("the address changed: enter the token again, so that it does not go to another place by mistake")
	}
	if err := (Repo{URL: s.URL, Branch: s.Branch, Folder: s.Folder, User: s.User, Token: sec.Token}).check(); err != nil {
		return View{}, err
	}
	old := slices.Clone(e.sources)
	fresh := i < 0
	if fresh {
		s.ID = randomHex(6)
		e.sources = append(e.sources, record{Source: s, Owned: map[string]Owned{}})
		i = len(e.sources) - 1
	} else {
		e.sources[i].Source = s
	}
	undo := func() { e.sources = old }
	if sec != kept {
		e.secrets[s.ID] = sec
		if err := e.sealed.Save(e.secrets); err != nil {
			e.restoreSecretLocked(s.ID, kept)
			undo()
			return View{}, err
		}
	}
	if err := e.saveLocked(); err != nil {
		if sec != kept {
			e.restoreSecretLocked(s.ID, kept)
			_ = e.sealed.Save(e.secrets)
		}
		undo()
		return View{}, err
	}
	if st := e.statusLocked(s.ID); !st.working {
		st.commit, st.files, st.plan, st.dueAt = "", nil, nil, time.Time{}
	}
	return e.viewLocked(e.sources[i]), nil
}

func (e *Engine) restoreSecretLocked(id string, s secret) {
	if s == (secret{}) {
		delete(e.secrets, id)
		return
	}
	e.secrets[id] = s
}

// Remove forgets a source. Its machines stay.
func (e *Engine) Remove(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(id)
	if i < 0 {
		return ErrNotFound
	}
	if e.statusLocked(id).working {
		return refusedf("something is being applied right now; wait for it")
	}
	old := slices.Clone(e.sources)
	e.sources = slices.Delete(e.sources, i, i+1)
	if err := e.saveLocked(); err != nil {
		e.sources = old
		return err
	}
	delete(e.status, id)
	if _, ok := e.secrets[id]; ok {
		delete(e.secrets, id)
		return e.sealed.Save(e.secrets)
	}
	return nil
}

// NewSecret makes the webhook's secret; it is shown this once.
func (e *Engine) NewSecret(id string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.indexLocked(id) < 0 {
		return "", ErrNotFound
	}
	old := e.secrets[id]
	now := old
	now.Hook = randomHex(24)
	e.secrets[id] = now
	if err := e.sealed.Save(e.secrets); err != nil {
		e.restoreSecretLocked(id, old)
		return "", err
	}
	return now.Hook, nil
}

// Hook gives what is needed to check a webhook call; the secret is empty for an unknown source.
func (e *Engine) Hook(id string) (provider, branch, secret string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if i := e.indexLocked(id); i >= 0 {
		return e.sources[i].Provider, e.sources[i].Branch, e.secrets[id].Hook
	}
	return "", "", ""
}

// Pushed has the source looked at soon.
func (e *Engine) Pushed(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.indexLocked(id) >= 0 {
		e.statusLocked(id).dueAt = time.Time{}
	}
}

// Run looks at every source now and then until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		e.mu.Lock()
		var due []string
		for _, r := range e.sources {
			if st := e.statusLocked(r.ID); !r.Paused && !st.working && !e.Now().Before(st.dueAt) {
				st.dueAt = e.Now().Add(every)
				due = append(due, r.ID)
			}
		}
		e.mu.Unlock()
		for _, id := range due {
			wg.Go(func() { e.tick(ctx, id) })
		}
	}
}

// tick looks at one source and, if it may, applies what differs.
func (e *Engine) tick(ctx context.Context, id string) {
	v, err := e.Check(ctx, id)
	if err != nil || v.Plan == nil || ctx.Err() != nil {
		return
	}
	e.mu.Lock()
	st := e.statusLocked(id)
	plan, now := *v.Plan, e.Now()
	differs := plan.Todo() > 0 || len(plan.Problems) > 0
	tell := differs && st.told != plan.ID && (v.Mode == Show || len(plan.Problems) > 0)
	if tell {
		st.told = plan.ID
	}
	apply := v.Mode == Auto && plan.Todo() > 0 && len(plan.Problems) == 0 && (st.failed != plan.ID || !now.Before(st.retry))
	e.mu.Unlock()
	switch {
	case tell && len(plan.Problems) > 0:
		e.Host.Notice("Machines from Git: "+v.Name, "The files of the repository have mistakes, so nothing is applied. The first: "+plan.Problems[0])
	case tell:
		e.Host.Notice("Machines from Git: "+v.Name, fmt.Sprintf("%d machines or networks differ from the repository. Look at them under Machines from Git.", plan.Todo()))
	}
	if !apply {
		return
	}
	run, err := e.Apply(ctx, id, Request{Plan: plan.ID}, "git: "+v.Name, func(string) {})
	if ctx.Err() != nil {
		return
	}
	var moved *Refused
	if errors.As(err, &moved) { // something changed in between; the next look sees it
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil && run.OK {
		st.failed, st.tries = "", 0
		return
	}
	if st.failed != plan.ID {
		st.failed, st.tries = plan.ID, 0
		why := ""
		for _, l := range run.Lines {
			if l.Bad {
				why = l.Text
				break
			}
		}
		if err != nil {
			why = err.Error()
		}
		go e.Host.Notice("Machines from Git: "+v.Name, "Not everything could be applied: "+why)
	}
	st.tries++
	st.retry = now.Add(min(time.Hour, every<<min(st.tries, 6)))
}

func (e *Engine) begin(id string) (record, secret, *status, func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(id)
	if i < 0 {
		return record{}, secret{}, nil, nil, ErrNotFound
	}
	st := e.statusLocked(id)
	if !st.busy.TryLock() {
		return record{}, secret{}, nil, nil, refusedf("the repository is being looked at or applied right now; try again in a moment")
	}
	st.working = true
	return e.sources[i], e.secrets[id], st, func() {
		e.mu.Lock()
		st.working = false
		e.mu.Unlock()
		st.busy.Unlock()
	}, nil
}

// Check fetches the newest files and compares.
func (e *Engine) Check(ctx context.Context, id string) (View, error) {
	r, sec, st, end, err := e.begin(id)
	if err != nil {
		return View{}, err
	}
	_, err = e.look(ctx, r, sec, st)
	end()
	if err != nil {
		v, verr := e.View(id)
		if verr != nil {
			return v, verr
		}
		return v, err
	}
	return e.View(id)
}

// look needs st.busy.
func (e *Engine) look(ctx context.Context, r record, sec secret, st *status) (Plan, error) {
	repo := Repo{URL: r.URL, Branch: r.Branch, Folder: r.Folder, User: r.User, Token: sec.Token}
	e.mu.Lock()
	commit, subject, files := st.commit, st.subject, st.files
	e.mu.Unlock()
	err := repo.check()
	head := ""
	if err == nil {
		head, err = e.Git.Head(ctx, repo)
	}
	if err == nil && (head != commit || files == nil) {
		commit, subject, files, err = e.Git.Read(ctx, repo)
	}
	var p Plan
	if err == nil {
		objs, problems := Parse(files)
		if len(files) == 0 {
			problems = append(problems, "there are no YAML files in "+orStr(r.Folder, "the repository"))
		}
		p = makePlan(objs, problems, e.world(ctx, objs, r.Owned), r.Owned, e.others(r.ID), false)
		p.Commit = commit
		p.seal()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st.checked = e.Now()
	if err != nil {
		st.err = err.Error()
		return p, err
	}
	st.err, st.commit, st.subject, st.files, st.plan = "", commit, subject, files, &p
	return p, nil
}

// others are the machines other sources look after.
func (e *Engine) others(id string) map[string]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]string{}
	for _, r := range e.sources {
		if r.ID != id {
			for _, o := range r.Owned {
				out[strings.ToLower(o.UUID)] = r.Name
			}
		}
	}
	return out
}

const reader = "git"

// world asks every host, and each machine a file or an owner names.
func (e *Engine) world(ctx context.Context, objs []Object, owned map[string]Owned) world {
	self, members := e.Host.Members()
	w := world{self: self, hosts: make([]worldHost, len(members)), machines: map[string]machineNow{}}
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			h := worldHost{id: m.ID, name: m.Name}
			var doms struct{ Domains []virt.Domain }
			var nets struct{ Networks []virt.VNetwork }
			if h.err = e.Host.Call(ctx, reader, m.ID, http.MethodGet, "/api/v1/domains", nil, &doms); h.err == nil {
				h.err = e.Host.Call(ctx, reader, m.ID, http.MethodGet, "/api/v1/networks", nil, &nets)
			}
			h.domains, h.networks = doms.Domains, nets.Networks
			w.hosts[i] = h
		})
	}
	wg.Wait()
	for _, o := range objs {
		if o.Machine == nil {
			continue
		}
		if h, d, _ := w.locate(o.Machine, owned); d != nil && !d.Template && d.Kind != "container" {
			w.machines[strings.ToLower(d.UUID)] = e.machineNow(ctx, h.id, d.UUID)
		}
	}
	return w
}

func (e *Engine) machineNow(ctx context.Context, host, uuid string) (m machineNow) {
	path := "/api/v1/domains/" + url.PathEscape(uuid)
	get := func(p string, out any) {
		if m.err == nil {
			m.err = e.Host.Call(ctx, reader, host, http.MethodGet, p, nil, out)
		}
	}
	var detail struct{ Devices []virt.Device }
	var plans struct{ Schedules []schedule.Schedule }
	get(path+"/settings", &m.settings)
	get(path, &detail)
	get(path+"/firewall", &m.firewall)
	get("/api/v1/schedules?domain="+url.QueryEscape(uuid), &plans)
	for _, d := range detail.Devices {
		if d.Kind == "disk" && m.disk == "" {
			m.disk, m.diskBytes = d.Target, d.CapacityBytes
		}
	}
	for _, s := range plans.Schedules {
		if s.Kind == schedule.Backups {
			m.backups = append(m.backups, s)
		}
	}
	return m
}

// Request is what somebody agreed to.
type Request struct {
	Plan string `json:"plan"`
	// Confirm names steps that need it ("Machine web-1"): taking a machine over, making a
	// deleted one again, letting one go.
	Confirm []string `json:"confirm"`
}

// Apply does the plan somebody saw. When the files or the machines are different by now,
// nothing happens.
func (e *Engine) Apply(ctx context.Context, id string, q Request, by string, report func(string)) (Run, error) {
	r, sec, st, end, err := e.begin(id)
	if err != nil {
		return Run{}, err
	}
	defer end()
	p, err := e.look(ctx, r, sec, st)
	if err != nil {
		return Run{}, err
	}
	if err := fits(p, q.Plan); err != nil {
		return Run{}, err
	}
	run := Run{At: e.Now().UTC(), By: by, Commit: p.Commit, OK: true, Lines: []Line{}}
	own := func(name string, o *Owned) error {
		return e.change(id, func(r *record) error {
			if o == nil {
				delete(r.Owned, name)
			} else {
				r.Owned[name] = *o
			}
			return nil
		})
	}
	e.perform(ctx, p, q.Confirm, by, &run, own, report)
	if len(run.Lines) > 0 {
		err = e.change(id, func(r *record) error {
			r.Runs = append([]Run{run}, r.Runs...)
			r.Runs = r.Runs[:min(len(r.Runs), keepRuns)]
			return nil
		})
	}
	e.mu.Lock()
	if i := e.indexLocked(id); i >= 0 {
		r = e.sources[i]
	}
	e.mu.Unlock()
	_, _ = e.look(ctx, r, sec, st) // what is left
	return run, err
}

func fits(p Plan, seen string) error {
	if len(p.Problems) > 0 {
		return refusedf("the files have mistakes, so nothing is applied: %s", p.Problems[0])
	}
	if p.ID != seen {
		return refusedf("the files or the machines have changed since you looked; look again")
	}
	return nil
}

// PlanFiles compares files an administrator handed over.
func (e *Engine) PlanFiles(ctx context.Context, files Files) (Plan, error) {
	if len(files) == 0 {
		return Plan{}, invalidf("there are no files")
	}
	if len(files) > maxFiles {
		return Plan{}, invalidf("more than %d files", maxFiles)
	}
	objs, problems := Parse(files)
	return makePlan(objs, problems, e.world(ctx, objs, nil), nil, e.others(""), true), nil
}

// ApplyFiles does the plan of handed over files.
func (e *Engine) ApplyFiles(ctx context.Context, files Files, q Request, by string, report func(string)) (Run, error) {
	p, err := e.PlanFiles(ctx, files)
	if err == nil {
		err = fits(p, q.Plan)
	}
	if err != nil {
		return Run{}, err
	}
	run := Run{At: e.Now().UTC(), By: by, OK: true, Lines: []Line{}}
	e.perform(ctx, p, q.Confirm, by, &run, nil, report)
	return run, nil
}

// perform goes through the steps. One that fails ends there; the others go on.
func (e *Engine) perform(ctx context.Context, p Plan, confirm []string, by string, run *Run, own func(string, *Owned) error, report func(string)) {
	say := func(f string, a ...any) {
		l := Line{Text: fmt.Sprintf(f, a...)}
		run.Lines = append(run.Lines, l)
		report(l.Text)
	}
	bad := func(s Step, err error) {
		l := Line{Text: fmt.Sprintf("%s %s: %v", s.Kind, s.Name, err), Bad: true}
		run.Lines, run.OK = append(run.Lines, l), false
		report(l.Text)
	}
	for _, s := range p.Steps {
		if ctx.Err() != nil {
			bad(s, errors.New("stopped before it"))
			return
		}
		if s.Action == Same || s.Action == Blocked || s.Action.asks() && !slices.Contains(confirm, s.Key()) {
			continue
		}
		if s.Action == Left {
			if err := own(s.Name, nil); err != nil {
				bad(s, err)
				continue
			}
			say("%s is no longer looked after; it stays as it is", s.Name)
			continue
		}
		if s.Action == Adopt {
			if err := own(s.Name, &Owned{UUID: s.UUID, Made: s.obj.Machine.made()}); err != nil {
				bad(s, err)
				continue
			}
			say("%s is looked after from now on", s.Name)
		}
		if s.Kind == "Machine" && (s.Action == Create || s.Action == Gone) {
			if err := e.make(ctx, s, by, own, say, report); err != nil {
				bad(s, err)
			}
			continue
		}
		err := e.calls(ctx, s, by, say)
		if err == nil && s.fresh {
			err = own(s.Name, &Owned{UUID: s.UUID, Made: s.obj.Machine.made()})
		}
		if err != nil {
			bad(s, err)
		}
	}
}

func (e *Engine) calls(ctx context.Context, s Step, by string, say func(string, ...any)) error {
	for _, c := range s.calls {
		if err := e.Host.Call(ctx, by, s.hostID, c.method, c.path, c.body, nil); err != nil {
			return fmt.Errorf("%s: %w", strings.TrimPrefix(c.say, s.Name+": "), err)
		}
		say("%s", c.say)
	}
	return nil
}

// make creates a machine, switched off, and then treats it like one that exists: firewall,
// backups and the rest come before its first start.
func (e *Engine) make(ctx context.Context, s Step, by string, own func(string, *Owned) error, say func(string, ...any), report func(string)) error {
	m := s.obj.Machine
	c := s.calls[0]
	report(c.say)
	var job struct{ ID, State, Result, Message string }
	if err := e.Host.Call(ctx, by, s.hostID, c.method, c.path, c.body, &job); err != nil {
		return err
	}
	for misses := 0; job.State == "running" || job.State == "queued"; {
		select {
		case <-ctx.Done():
			return errors.New("VirtoMir stopped while it was being made; the next look finds it")
		case <-time.After(e.JobPoll):
		}
		next := job
		if err := e.Host.Call(ctx, by, s.hostID, http.MethodGet, "/api/v1/jobs/"+url.PathEscape(job.ID), nil, &next); err != nil {
			if misses++; misses > 30 {
				return fmt.Errorf("nobody knows whether it was made: %w", err)
			}
			continue
		}
		misses = 0
		if next.Message != "" && next.Message != job.Message {
			report(m.Name + ": " + next.Message)
		}
		job = next
	}
	if job.State != "succeeded" {
		return errors.New(orStr(job.Message, "it could not be made"))
	}
	uuid := job.Result
	if uuid == "" {
		return errors.New("it was made, but its number is not known")
	}
	say("%s is made", m.Name)
	if own != nil {
		if err := own(m.Name, &Owned{UUID: uuid, Made: m.made(), Fresh: true}); err != nil {
			return err
		}
	}
	var d virt.Domain
	if err := e.Host.Call(ctx, reader, s.hostID, http.MethodGet, "/api/v1/domains/"+url.PathEscape(uuid), nil, &d); err != nil {
		return err
	}
	now := e.machineNow(ctx, s.hostID, uuid)
	if now.err != nil {
		return now.err
	}
	after := Step{Name: s.Name, hostID: s.hostID}
	after.compare(m.started(), d, now)
	if err := e.calls(ctx, after, by, say); err != nil || own == nil {
		return err
	}
	return own(m.Name, &Owned{UUID: uuid, Made: m.made()})
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
