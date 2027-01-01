package workflows

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/sealed"
)

// Machine is a virtual machine of the cluster.
type Machine struct {
	UUID, Name, Host string
	On               bool
}

// Host is what steps need of VirtoMir.
type Host interface {
	// Machine finds one on whatever host it is now.
	Machine(ctx context.Context, uuid string) (Machine, error)
	// Call is a request of VirtoMir's own API; by is who it is done for.
	Call(ctx context.Context, by, host, method, path string, in, out any) error
	Notice(subject, text string)
}

const (
	keepRuns  = 20
	maxOutput = 4000
	// quiet is how long an alert of the same subject does not start the same workflow again:
	// a restart that does not help must not go round in circles.
	quiet = 10 * time.Minute
)

// Engine keeps the workflows and runs them.
type Engine struct {
	Host Host
	Log  *slog.Logger
	Now  func() time.Time
	// Poll is how often a step that waits looks again.
	Poll time.Duration
	// Dial reaches a port of a machine.
	Dial func(ctx context.Context, address string) error

	mu      sync.Mutex
	path    string
	flows   []Workflow
	runs    []Run // newest first
	secrets map[string]string
	sealed  *sealed.File
	active  map[string]*active // by run
	last    map[string]time.Time
	next    map[string]time.Time
	ctx     context.Context // ends with Run
	wg      sync.WaitGroup
}

type active struct {
	cancel context.CancelFunc
	answer chan string // who let it go on; "" ends it
}

type file struct {
	Workflows []Workflow `json:"workflows"`
	Runs      []Run      `json:"runs"`
}

// Open reads the workflows of the state folder; an error says that a broken file was set aside.
func Open(dir string, h Host, log *slog.Logger) (*Engine, error) {
	e := &Engine{Host: h, Log: log, Now: time.Now, Poll: 2 * time.Second, Dial: dial, path: filepath.Join(dir, "workflows.json"),
		secrets: map[string]string{}, active: map[string]*active{}, last: map[string]time.Time{}, next: map[string]time.Time{}}
	var err1, err2 error
	e.sealed, err1 = sealed.Open(filepath.Join(dir, "workflows.sealed"), &e.secrets)
	if e.secrets == nil {
		e.secrets = map[string]string{}
	}
	raw, err := os.ReadFile(e.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		err2 = err
	default:
		var f file
		if err := json.Unmarshal(raw, &f); err != nil {
			err2 = atomicfile.Quarantine(e.path, err)
			break
		}
		e.flows, e.runs = f.Workflows, f.Runs
	}
	now := e.Now().UTC()
	for i := range e.runs { // VirtoMir ended in the middle: nothing is repeated by itself
		if r := &e.runs[i]; r.Finished == nil {
			r.State, r.Finished = Stopped, &now
			for k := range r.Steps {
				if s := &r.Steps[k]; s.State == Running || s.State == Waiting {
					s.State, s.Finished, s.Output = Stopped, &now, "VirtoMir ended while this step ran; whether it was done is not known"
				}
			}
		}
	}
	return e, errors.Join(err1, err2)
}

func dial(ctx context.Context, address string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", address)
	if err == nil {
		_ = c.Close()
	}
	return err
}

func (e *Engine) saveLocked() error {
	raw, err := json.MarshalIndent(file{e.flows, e.runs}, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(e.path, raw, 0o600)
}

func (e *Engine) indexLocked(id string) int {
	return slices.IndexFunc(e.flows, func(w Workflow) bool { return w.ID == id })
}

// View is a workflow with what is known about it.
type View struct {
	Workflow
	HasSecret bool       `json:"hasSecret"`
	Next      *time.Time `json:"next,omitempty"`
	Runs      []Run      `json:"runs"`
}

func (e *Engine) List() []View {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]View, 0, len(e.flows))
	for _, w := range e.flows {
		v := View{Workflow: w, HasSecret: e.secrets[w.ID] != "", Runs: []Run{}}
		if w.Enabled && w.When.Kind == "time" {
			n := w.When.schedule().Next(e.Now())
			v.Next = &n
		}
		for _, r := range e.runs {
			if r.Workflow == w.ID {
				r.Steps = slices.Clone(r.Steps)
				v.Runs = append(v.Runs, r)
			}
		}
		out = append(out, v)
	}
	return out
}

// Save adds a workflow (without an ID) or changes one. A run that goes on keeps its old steps.
func (e *Engine) Save(w Workflow) (Workflow, error) {
	if err := w.check(); err != nil {
		return w, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	old := slices.Clone(e.flows)
	if w.ID == "" {
		if len(e.flows) >= maxWorkflow {
			return w, invalidf("at most %d workflows", maxWorkflow)
		}
		w.ID = randomHex(6)
		e.flows = append(e.flows, w)
	} else if i := e.indexLocked(w.ID); i >= 0 {
		e.flows[i] = w
	} else {
		return w, ErrNotFound
	}
	if err := e.saveLocked(); err != nil {
		e.flows = old
		return w, err
	}
	delete(e.next, w.ID)
	return w, nil
}

// Remove deletes a workflow and its history.
func (e *Engine) Remove(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(id)
	if i < 0 {
		return ErrNotFound
	}
	if e.busyLocked(id) {
		return refusedf("it is running; stop it first")
	}
	flows, runs := slices.Clone(e.flows), slices.Clone(e.runs)
	e.flows = slices.Delete(e.flows, i, i+1)
	e.runs = slices.DeleteFunc(e.runs, func(r Run) bool { return r.Workflow == id })
	if err := e.saveLocked(); err != nil {
		e.flows, e.runs = flows, runs
		return err
	}
	delete(e.next, id)
	if e.secrets[id] != "" {
		delete(e.secrets, id)
		return e.sealed.Save(e.secrets)
	}
	return nil
}

func (e *Engine) busyLocked(id string) bool {
	return slices.ContainsFunc(e.runs, func(r Run) bool { return r.Workflow == id && r.Finished == nil })
}

// NewSecret makes what another system has to send to start the workflow; shown this once.
func (e *Engine) NewSecret(id string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.indexLocked(id) < 0 {
		return "", ErrNotFound
	}
	old := e.secrets[id]
	e.secrets[id] = randomHex(24)
	if err := e.sealed.Save(e.secrets); err != nil {
		if e.secrets[id] = old; old == "" {
			delete(e.secrets, id)
		}
		return "", err
	}
	return e.secrets[id], nil
}

// Called starts a workflow another system asks for. False: the secret is wrong, or nothing of
// that name can be called.
func (e *Engine) Called(id, secret string) (Run, bool, error) {
	e.mu.Lock()
	want, ok := e.secrets[id], false
	if i := e.indexLocked(id); i >= 0 {
		ok = e.flows[i].Enabled && e.flows[i].When.Kind == "call"
	}
	e.mu.Unlock()
	if want == "" || subtle.ConstantTimeCompare([]byte(want), []byte(secret)) != 1 || !ok {
		return Run{}, false, nil
	}
	r, err := e.Start(id, "a call", "", "")
	return r, true, err
}

// Alert starts the workflows that wait for it. It returns at once.
func (e *Engine) Alert(kind, subjectID, subject, message string) {
	e.mu.Lock()
	var due []string
	now := e.Now()
	for _, w := range e.flows {
		if !w.Enabled || w.When.Kind != "alert" || !slices.Contains(w.When.Alerts, kind) ||
			len(w.When.Machines) > 0 && !slices.ContainsFunc(w.When.Machines, func(m string) bool { return strings.EqualFold(m, subjectID) }) {
			continue
		}
		key := w.ID + " " + strings.ToLower(subjectID)
		if t, ok := e.last[key]; ok && now.Sub(t) < quiet {
			continue
		}
		e.last[key] = now
		due = append(due, w.ID)
	}
	e.mu.Unlock()
	if !uuidRE.MatchString(subjectID) {
		subjectID = ""
	}
	for _, id := range due {
		if _, err := e.Start(id, "the alert: "+orStr(message, subject), subjectID, message); err != nil {
			e.Log.Warn("workflow not started by an alert", "workflow", id, "err", err)
		}
	}
}

// Run starts workflows when their time comes, until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	defer e.wg.Wait()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		e.tick()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tick starts what is due. Times that passed while VirtoMir was off are not made up for.
func (e *Engine) tick() {
	e.mu.Lock()
	now := e.Now()
	var due []string
	for _, w := range e.flows {
		if !w.Enabled || w.When.Kind != "time" {
			delete(e.next, w.ID)
			continue
		}
		n, known := e.next[w.ID]
		if known && now.Before(n) {
			continue
		}
		if known {
			due = append(due, w.ID)
		}
		e.next[w.ID] = w.When.schedule().Next(now)
	}
	e.mu.Unlock()
	for _, id := range due {
		if _, err := e.Start(id, "its schedule", "", ""); err != nil {
			e.Log.Warn("workflow not started on time", "workflow", id, "err", err)
		}
	}
}

// Start runs a workflow now. Only one run of each goes on at a time.
func (e *Engine) Start(id, by, trigger, message string) (Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := e.indexLocked(id)
	if i < 0 {
		return Run{}, ErrNotFound
	}
	if e.ctx == nil || e.ctx.Err() != nil {
		return Run{}, refusedf("VirtoMir is starting or ending; try again in a moment")
	}
	if e.busyLocked(id) {
		return Run{}, refusedf("it is running already")
	}
	w := e.flows[i]
	if trigger == "" && w.needsTrigger() {
		return Run{}, refusedf("it works on the machine an alert is about, so only an alert can start it")
	}
	r := Run{ID: randomHex(6), Workflow: id, By: by, Started: e.Now().UTC(), State: Running, Steps: []Result{}}
	for _, s := range w.Steps {
		r.Steps = append(r.Steps, Result{Step: s})
	}
	for _, s := range w.OnFailure {
		r.Steps = append(r.Steps, Result{Step: s, OnFailure: true})
	}
	old := e.runs
	e.runs = append([]Run{r}, e.runs...)
	n := 0
	e.runs = slices.DeleteFunc(e.runs, func(x Run) bool {
		if x.Workflow == id {
			n++
		}
		return x.Workflow == id && n > keepRuns
	})
	if err := e.saveLocked(); err != nil {
		e.runs = old
		return Run{}, err
	}
	ctx, cancel := context.WithCancel(e.ctx)
	a := &active{cancel: cancel, answer: make(chan string, 1)}
	e.active[r.ID] = a
	e.wg.Go(func() {
		defer cancel()
		e.perform(ctx, a, w, r, trigger, message)
	})
	return r, nil // update never writes into these steps, it changes a copy
}

func (w Workflow) needsTrigger() bool {
	return slices.ContainsFunc(slices.Concat(w.Steps, w.OnFailure), func(s Step) bool { return slices.Contains(s.Machines, Trigger) })
}

// Stop ends a run after what it is doing; the rest is not done, and neither is what is meant
// for a failure.
func (e *Engine) Stop(run string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.active[run]
	if a == nil {
		return refusedf("it is not running any more")
	}
	a.cancel()
	return nil
}

// Answer lets a run that waits for a person go on, or has the step fail.
func (e *Engine) Answer(run, by string, yes bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.active[run]
	i := slices.IndexFunc(e.runs, func(r Run) bool { return r.ID == run })
	if a == nil || i < 0 || e.runs[i].State != Waiting {
		return refusedf("it does not wait for an answer")
	}
	if !yes {
		by = ""
	}
	e.runs[i].State = Running // one answer each: a second one must not count for a later question
	a.answer <- by
	return nil
}

// update changes a run and keeps it.
func (e *Engine) update(id string, f func(*Run)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.runs, func(r Run) bool { return r.ID == id })
	if i < 0 {
		return
	}
	e.runs[i].Steps = slices.Clone(e.runs[i].Steps)
	f(&e.runs[i])
	if err := e.saveLocked(); err != nil {
		e.Log.Warn("workflow run not saved", "err", err)
	}
}

func (e *Engine) perform(ctx context.Context, a *active, w Workflow, r Run, trigger, message string) {
	failed, why := false, ""
	for i, res := range r.Steps {
		if res.OnFailure != failed || ctx.Err() != nil {
			e.update(r.ID, func(r *Run) { r.Steps[i].State = Skipped })
			continue
		}
		began := e.Now().UTC()
		state := Running
		if res.Step.Kind == Ask {
			state = Waiting
		}
		e.update(r.ID, func(r *Run) { r.State, r.Steps[i].State, r.Steps[i].Started = state, state, &began })
		out, err := e.step(ctx, a, job{w: w, run: r.ID, step: res.Step, trigger: trigger, message: message, why: why})
		end := e.Now().UTC()
		state = Done
		if err != nil {
			state = Failed
			if ctx.Err() != nil {
				state, err = Stopped, errors.New("stopped")
			}
			out = strings.TrimSpace(out + "\n" + err.Error())
		}
		e.update(r.ID, func(r *Run) {
			r.State, r.Steps[i].State, r.Steps[i].Finished, r.Steps[i].Output = Running, state, &end, tail(out, maxOutput)
		})
		if state == Failed && !res.Step.GoOn && !failed {
			failed, why = true, err.Error()
		}
	}
	end, state := e.Now().UTC(), Done
	switch {
	case ctx.Err() != nil:
		state = Stopped
	case failed:
		state = Failed
	}
	e.update(r.ID, func(r *Run) { r.State, r.Finished = state, &end })
	e.mu.Lock()
	delete(e.active, r.ID)
	e.mu.Unlock()
	e.Log.Info("workflow ended", "workflow", w.Name, "state", state)
	if state == Failed && !slices.ContainsFunc(w.OnFailure, func(s Step) bool { return s.Kind == Tell }) {
		e.Host.Notice("Workflow failed: "+w.Name, why)
	}
}

type job struct {
	w                     Workflow
	run                   string
	step                  Step
	trigger, message, why string
}

func (j job) by() string { return "workflow: " + j.w.Name }

// fill puts what is known into a text.
func (j job) fill(text string) string {
	return strings.NewReplacer("{workflow}", j.w.Name, "{alert}", j.message, "{error}", j.why).Replace(text)
}

func (e *Engine) step(ctx context.Context, a *active, j job) (string, error) {
	s := j.step
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.Seconds)*time.Second+map[bool]time.Duration{true: time.Minute}[s.Kind == Wait || s.Kind == Tell])
	defer cancel()
	late := func(err error) error {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("not done within %s", time.Duration(s.Seconds)*time.Second)
		}
		return err
	}
	switch s.Kind {
	case Wait:
		return "", sleep(ctx, time.Duration(s.Seconds)*time.Second)
	case Tell:
		e.Host.Notice(j.w.Name, j.fill(s.Text))
		return "", nil
	case Ask:
		e.Host.Notice("Waits for you: "+j.w.Name, j.fill(s.Text))
		select {
		case by := <-a.answer:
			if by == "" {
				return "", errors.New("somebody said no")
			}
			return by + " let it go on", nil
		case <-ctx.Done():
			return "", late(errors.New("nobody answered"))
		}
	case Call:
		return "", late(call(ctx, j))
	}
	var out []string
	for _, id := range s.Machines {
		if id == Trigger {
			id = j.trigger
		}
		m, err := e.Host.Machine(ctx, id)
		if err != nil {
			return strings.Join(out, "\n"), late(err)
		}
		said, err := e.machine(ctx, j, m)
		if said != "" {
			out = append(out, m.Name+": "+said)
		}
		if err != nil {
			return strings.Join(out, "\n"), fmt.Errorf("%s: %w", m.Name, late(err))
		}
	}
	return strings.Join(out, "\n"), nil
}

// until asks again and again.
func (e *Engine) until(ctx context.Context, f func() (bool, error)) error {
	for {
		ok, err := f()
		if ok {
			return nil
		}
		if werr := sleep(ctx, e.Poll); werr != nil {
			return errors.Join(err, werr)
		}
	}
}

func (e *Engine) machine(ctx context.Context, j job, m Machine) (string, error) {
	s, path := j.step, "/api/v1/domains/"+url.PathEscape(m.UUID)
	do := func(method, p string, in, out any) error { return e.Host.Call(ctx, j.by(), m.Host, method, p, in, out) }
	off := func() error {
		return e.until(ctx, func() (bool, error) {
			now, err := e.Host.Machine(ctx, m.UUID)
			return err == nil && !now.On, err
		})
	}
	switch s.Kind {
	case Power:
		if want := s.Action == "start"; want == m.On && s.Action != "reboot" {
			return map[bool]string{true: "runs already", false: "is off already"}[want], nil
		}
		if err := do(http.MethodPost, path+"/actions/"+s.Action, nil, nil); err != nil {
			return "", err
		}
		if s.Action == "shutdown" {
			return "", off()
		}
		return "", nil
	case Snapshot:
		prefix := "wf-" + j.w.ID + "-"
		name := prefix + e.Now().UTC().Format("20060102-150405")
		if err := do(http.MethodPost, path+"/snapshots", map[string]string{"name": name, "description": "Made by the workflow " + j.w.Name}, nil); err != nil {
			return "", err
		}
		var have struct{ Snapshots []struct{ Name string } }
		if err := do(http.MethodGet, path+"/snapshots", nil, &have); err != nil {
			return name + "; older ones could not be looked at: " + err.Error(), nil
		}
		var mine []string
		for _, x := range have.Snapshots {
			if strings.HasPrefix(x.Name, prefix) {
				mine = append(mine, x.Name)
			}
		}
		slices.Sort(mine)
		for _, old := range mine[:max(0, len(mine)-s.Keep)] {
			if err := do(http.MethodDelete, path+"/snapshots/"+url.PathEscape(old), nil, nil); err != nil {
				return name + "; the older " + old + " stays: " + err.Error(), nil
			}
		}
		return name, nil
	case Backup:
		var b struct{ ID, State, Result, Message string }
		if err := do(http.MethodPost, path+"/backup", nil, &b); err != nil {
			return "", err
		}
		err := e.until(ctx, func() (bool, error) {
			if b.State != "running" && b.State != "queued" {
				return true, nil
			}
			next := b
			next.Message = ""
			if err := do(http.MethodGet, "/api/v1/jobs/"+url.PathEscape(b.ID), nil, &next); err != nil {
				return false, err
			}
			b = next
			return b.State != "running" && b.State != "queued", nil
		})
		if err == nil && b.State != "succeeded" {
			err = errors.New(orStr(b.Message, "the backup failed"))
		}
		return b.Result, err
	case Command:
		return e.command(ctx, j, m)
	case Until:
		if s.Check == "off" {
			return "", off()
		}
		if s.Check == "agent" {
			return "", e.until(ctx, func() (bool, error) {
				_, err := e.exec(ctx, j, m, "exit 0")
				return err == nil, err
			})
		}
		at := ""
		err := e.until(ctx, func() (bool, error) {
			var d struct {
				Devices []struct{ Addresses []string }
			}
			if err := do(http.MethodGet, path, nil, &d); err != nil {
				return false, err
			}
			err := errors.New("its address is not known")
			for _, dev := range d.Devices {
				for _, a := range dev.Addresses {
					ip, _, _ := strings.Cut(a, "/")
					if p := net.ParseIP(ip); p == nil || p.IsLoopback() || p.IsLinkLocalUnicast() {
						continue
					}
					at = net.JoinHostPort(ip, strconv.Itoa(s.Port))
					if err = e.Dial(ctx, at); err == nil {
						return true, nil
					}
				}
			}
			return false, err
		})
		return at, err
	}
	return "", fmt.Errorf("%q is not known", s.Kind)
}

type execResult struct {
	Stdout, Stderr string
	ExitCode       int
}

func (e *Engine) exec(ctx context.Context, j job, m Machine, script string) (r execResult, err error) {
	err = e.Host.Call(ctx, j.by(), m.Host, http.MethodPost, "/api/v1/domains/"+url.PathEscape(m.UUID)+"/guest/exec", map[string]any{"argv": []string{"/bin/sh", "-c", script}}, &r)
	return r, err
}

// command runs a script of any length of time: it is started in the background of the machine,
// writes to a folder of its own there, and is asked about until it has ended.
func (e *Engine) command(ctx context.Context, j job, m Machine) (string, error) {
	script := "export VIRTOMIR_WORKFLOW=" + quote(j.w.Name) + " VIRTOMIR_MACHINE=" + quote(m.Name) + " VIRTOMIR_ALERT=" + quote(j.message) + "\n" + j.step.Script + "\n"
	r, err := e.exec(ctx, j, m, `umask 077; d=$(mktemp -d) && echo `+base64.StdEncoding.EncodeToString([]byte(script))+` | base64 -d > "$d/s" || exit 1
(sh "$d/s" > "$d/out" 2>&1 < /dev/null; echo $? > "$d/rc.new"; mv "$d/rc.new" "$d/rc") > /dev/null 2>&1 < /dev/null &
echo "$d $!"`)
	if err != nil {
		return "", err
	}
	dir, pid, _ := strings.Cut(strings.TrimSpace(r.Stdout), " ")
	if _, nerr := strconv.Atoi(pid); r.ExitCode != 0 || nerr != nil || !strings.HasPrefix(dir, "/") || strings.ContainsAny(dir, "'\n") {
		return "", fmt.Errorf("the machine could not start the script: %s", tail(r.Stderr, 300))
	}
	code, out := "", ""
	err = e.until(ctx, func() (bool, error) {
		r, err := e.exec(ctx, j, m, `d='`+dir+`'; if [ -f "$d/rc" ]; then cat "$d/rc"; tail -c 3500 "$d/out"; rm -rf "$d"; elif kill -0 `+pid+` 2>/dev/null; then echo wait; else echo gone; fi`)
		if err != nil { // restarting, or busy
			return false, err
		}
		first, rest, _ := strings.Cut(r.Stdout, "\n")
		if first == "wait" || first == "" {
			return false, nil
		}
		code, out = first, strings.TrimSpace(rest)
		return true, nil
	})
	switch {
	case err != nil:
		return out, fmt.Errorf("%w; the script may still run in the machine", err)
	case code == "gone":
		return out, errors.New("the script ended without a result: the machine restarted, or something stopped it")
	case code != "0":
		return out, fmt.Errorf("the script ended with %s", code)
	}
	return out, nil
}

var caller = &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func call(ctx context.Context, j job) error {
	body, _ := json.Marshal(map[string]string{"workflow": j.w.Name, "run": j.run, "text": j.fill(j.step.Text), "alert": j.message, "error": j.why})
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, j.step.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("the address is not valid")
	}
	r.Header.Set("Content-Type", "application/json")
	res, err := caller.Do(r)
	if err != nil {
		var u *url.Error // its text has the address, which may hold a key
		if errors.As(err, &u) {
			err = u.Err
		}
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("the other side answered %s", res.Status)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, "\x00", ""), "'", `'\''`) + "'"
}

func tail(s string, n int) string {
	if s = strings.TrimSpace(s); len(s) > n {
		return "…" + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
