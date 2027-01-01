package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/lcm"
	"github.com/onurbaydas/virtomir/internal/resilience/health"
	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

// Keeping machines up: hardware that is about to fail (internal/resilience/health), and
// emptying a host before it does.

const (
	healthEvery = 15 * time.Minute
	// evacuateAgain keeps a host from being emptied over and over by itself.
	evacuateAgain = 24 * time.Hour
)

// healthSettings are of this host.
type healthSettings struct {
	// AutoEvacuate empties this host when something on it is failing now and the others have
	// room for its machines.
	AutoEvacuate bool `json:"autoEvacuate"`
	// LastEvacuation is when that last happened.
	LastEvacuation time.Time `json:"lastEvacuation,omitzero"`
}

type resilienceAPI struct {
	s        *Server
	health   *health.Store
	hardware *health.Collector
	settings *shared.Doc[healthSettings]
	apps     *appsAPI
	power    *powerAPI // switching empty hosts off and on
	energy   *energyAPI

	looking sync.Mutex
	mu      sync.Mutex
	danger  int    // looks in a row that found this host failing
	job     string // the evacuation that was started last
	refused string // why this host was not emptied by itself
}

// newResilienceAPI opens what is kept in dir ("" keeps nothing). Files that cannot be read are
// moved aside and logged; the rest works.
func newResilienceAPI(s *Server, dir string) *resilienceAPI {
	file := func(name string) string {
		if dir == "" {
			return ""
		}
		return filepath.Join(dir, name)
	}
	a := &resilienceAPI{s: s, hardware: health.Host()}
	var err error
	if a.health, err = health.Open(file("health.json")); err != nil {
		s.log.Warn("host health history", "err", err)
	}
	if a.settings, err = shared.Open("host health settings", file("health-settings.json"), func(*healthSettings) error { return nil }); err != nil {
		s.log.Warn("host health settings", "err", err)
	}
	if a.settings == nil { // unreadable: nothing happens by itself
		a.settings, _ = shared.Open("host health settings", "", func(*healthSettings) error { return nil })
	}
	a.apps = newAppsAPI(s, file("app-checks.json"))
	a.power = newPowerAPI(s, file("host-power.json"))
	a.energy = newEnergyAPI(s, dir)
	return a
}

func (a *resilienceAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/resilience/health", a.getHostHealth)
	mux.HandleFunc("GET /api/v1/resilience/health/history", a.getHostHealthHistory)
	mux.HandleFunc("POST /api/v1/resilience/health/look", a.lookAtHost)
	mux.HandleFunc("PUT /api/v1/resilience/health/settings", a.setHostHealth)
	mux.HandleFunc("GET /api/v1/resilience/evacuation", a.getEvacuation)
	mux.HandleFunc("POST /api/v1/resilience/evacuation", a.startEvacuation)
	a.apps.routes(mux)
	a.power.routes(mux)
	a.energy.routes(mux)
}

// Run looks at the hardware every quarter of an hour and at the applications all the time.
func (a *resilienceAPI) Run(ctx context.Context) {
	go a.apps.Run(ctx)
	go a.power.Run(ctx)
	go a.energy.Run(ctx)
	t := time.NewTicker(healthEvery)
	defer t.Stop()
	for {
		a.look(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func inDanger(fs []health.Finding) (health.Finding, bool) {
	for _, f := range fs {
		if f.HostAtRisk && f.Urgency == health.Now {
			return f, true
		}
	}
	return health.Finding{}, false
}

func (a *resilienceAPI) look(ctx context.Context, now time.Time) {
	a.looking.Lock()
	defer a.looking.Unlock()
	l := a.hardware.Look(ctx, now)
	if ctx.Err() != nil {
		return
	}
	all, fresh, err := a.health.Add(l)
	if err != nil {
		a.s.log.Warn("host health not saved", "err", err)
	}
	for _, f := range fresh {
		if f.Urgency == health.Watch {
			continue
		}
		a.s.log.Warn("host health", "part", f.Name, "urgency", f.Urgency, "finding", f.Text)
		if a.s.alerts != nil {
			go a.s.alerts.Notice("Health of "+a.s.hostName, f.Text)
		}
	}
	a.autoEvacuate(ctx, all, now)
}

// autoEvacuate empties this host when two looks in a row found it failing.
func (a *resilienceAPI) autoEvacuate(ctx context.Context, all []health.Finding, now time.Time) {
	f, bad := inDanger(all)
	a.mu.Lock()
	if bad {
		a.danger++
	} else {
		a.danger, a.refused = 0, ""
	}
	sure := a.danger >= 2
	a.mu.Unlock()
	set := a.settings.Get()
	if !sure || !set.AutoEvacuate || now.Sub(set.LastEvacuation) < evacuateAgain || !a.clustered() {
		return
	}
	id := auth.Identity{Name: "host health", Role: auth.Admin}
	_, err := a.evacuate(ctx, id, "Empty this host: "+f.Name+" is failing")
	a.mu.Lock()
	before := a.refused
	a.refused = ""
	if err != nil {
		a.refused = err.Error()
	}
	told := a.refused == before
	a.mu.Unlock()
	if err != nil {
		if !told && a.s.alerts != nil {
			go a.s.alerts.Notice("Health of "+a.s.hostName, "This host should be emptied but cannot: "+err.Error())
		}
		return
	}
	if _, err := a.settings.Change(func(h *healthSettings) error { h.LastEvacuation = now.UTC(); return nil }); err != nil {
		a.s.log.Warn("host health settings", "err", err)
	}
	a.s.record(activity.Entry{User: id.Name, Method: http.MethodPost, Path: "/api/v1/resilience/evacuation", Status: http.StatusAccepted, Detail: f.Text})
}

func (a *resilienceAPI) clustered() bool { return a.s.cluster != nil && a.s.cluster.Clustered() }

// ---- Health ---------------------------------------------------------------------------------

type hostHealthView struct {
	health.Look
	Findings []health.Finding `json:"findings"`
	Settings healthSettings   `json:"settings"`
	// Clustered: there are other hosts the machines could go to.
	Clustered bool `json:"clustered"`
	// Refused is why this host, though failing, was not emptied by itself.
	Refused string `json:"refused,omitempty"`
}

func (a *resilienceAPI) view() hostHealthView {
	l, fs := a.health.State()
	if l.Readings == nil {
		l.Readings, l.Sources = []health.Reading{}, []health.Source{}
	}
	if fs == nil {
		fs = []health.Finding{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return hostHealthView{Look: l, Findings: fs, Settings: a.settings.Get(), Clustered: a.clustered(), Refused: a.refused}
}

func (a *resilienceAPI) getHostHealth(w http.ResponseWriter, _ *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.view())
}

func (a *resilienceAPI) getHostHealthHistory(w http.ResponseWriter, r *http.Request) {
	pts := a.health.History(r.URL.Query().Get("key"))
	if pts == nil {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "nothing is known about this part"})
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"points": pts})
}

func (a *resilienceAPI) lookAtHost(w http.ResponseWriter, r *http.Request) {
	a.look(context.WithoutCancel(r.Context()), time.Now())
	a.s.writeJSON(w, http.StatusOK, a.view())
}

func (a *resilienceAPI) setHostHealth(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AutoEvacuate bool `json:"autoEvacuate"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	if b.AutoEvacuate && !a.clustered() {
		a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": "this host is not in a cluster: there is nowhere for its machines to go"})
		return
	}
	if _, err := a.settings.Change(func(h *healthSettings) error { h.AutoEvacuate = b.AutoEvacuate; return nil }); err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.view())
}

// ---- Emptying this host ---------------------------------------------------------------------

type evacuationPlan struct {
	Moves []lcm.PlannedMove `json:"moves"`
	// Stays are running machines that cannot move while they run; they do not hold up the rest.
	Stays []string `json:"stays"`
	// Problems keep the evacuation from starting: the others have no room.
	Problems []string `json:"problems"`
	Job      string   `json:"job,omitempty"`
}

// planEvacuation says where every running machine of this host would go. Hosts that are failing
// themselves take none.
func (a *resilienceAPI) planEvacuation(ctx context.Context, id auth.Identity) (evacuationPlan, error) {
	p := evacuationPlan{Moves: []lcm.PlannedMove{}, Stays: []string{}, Problems: []string{}}
	if !a.clustered() {
		return p, &httpError{http.StatusConflict, "this host is not in a cluster: there is nowhere for its machines to go"}
	}
	d := &lcmDriver{s: a.s, id: id}
	self := a.s.cluster.SelfID()
	vms, err := d.RunningVMs(ctx, self)
	if err != nil {
		return p, err
	}
	movable := vms[:0:0]
	for _, v := range vms {
		if v.Running && v.HasHostDevice {
			p.Stays = append(p.Stays, v.Name+" uses a device of this host")
			continue
		}
		movable = append(movable, v)
	}
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		return p, err
	}
	for _, x := range doms {
		if x.Kind == "container" && x.State == "running" {
			p.Stays = append(p.Stays, x.Name+" is a container; containers cannot move while they run")
		}
	}
	var targets []lcm.Target
	nodes, _ := a.s.cluster.Members()
	for _, n := range nodes {
		if n.ID == self {
			continue
		}
		var h hostHealthView
		if err := a.s.callHost(ctx, id, n.ID, http.MethodGet, "/api/v1/resilience/health", nil, &h); err == nil {
			if _, bad := inDanger(h.Findings); bad {
				continue
			}
		}
		if free, err := d.FreeMemory(ctx, n.ID); err == nil {
			targets = append(targets, lcm.Target{HostID: n.ID, Name: n.Name, FreeKiB: free})
		}
	}
	moves, problems := lcm.EvacuationFeasible(movable, targets, func(vm, target string) ([]string, []string) {
		hard, soft, err := d.CheckPlacement(ctx, vm, target)
		if err != nil {
			return []string{err.Error()}, nil
		}
		return hard, soft
	})
	p.Moves, p.Problems = append(p.Moves, moves...), append(p.Problems, problems...)
	return p, nil
}

// evacuate moves every running machine away, one at a time, unless one of them has no place.
func (a *resilienceAPI) evacuate(ctx context.Context, id auth.Identity, title string) (jobs.Job, error) {
	conflict := func(msg string) (jobs.Job, error) {
		return jobs.Job{}, &httpError{http.StatusConflict, msg}
	}
	if a.s.lcm != nil {
		if _, busy := a.s.lcm.Active(); busy {
			return conflict("a rolling upgrade is running; it moves machines itself")
		}
	}
	p, err := a.planEvacuation(ctx, id)
	if err != nil {
		return jobs.Job{}, err
	}
	if len(p.Problems) > 0 {
		return conflict(strings.Join(p.Problems, "; "))
	}
	if len(p.Moves) == 0 {
		return conflict("no running machine can be moved away from this host")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if j, ok := a.s.jobs.Get(a.job); ok && j.State == jobs.Running {
		return conflict("this host is being emptied already")
	}
	j := a.s.jobs.Start("evacuate", title, func(ctx context.Context, report func(string)) (string, error) {
		return a.runEvacuation(ctx, id, p.Moves, report)
	})
	a.job = j.ID
	return j, nil
}

func (a *resilienceAPI) runEvacuation(ctx context.Context, id auth.Identity, moves []lcm.PlannedMove, report func(string)) (string, error) {
	d := &lcmDriver{s: a.s, id: id}
	self := a.s.cluster.SelfID()
	var failed []string
	for i, m := range moves {
		report(fmt.Sprintf("%d of %d: %s to %s", i+1, len(moves), m.VMName, m.TargetHostName))
		var err error
		// The target may have filled up since the plan was made.
		if free, ferr := d.FreeMemory(ctx, m.TargetHostID); ferr != nil {
			err = ferr
		} else if free < int64(m.MemKiB) {
			err = errors.New(m.TargetHostName + " has no room for it any more")
		}
		if err == nil {
			err = a.moveAway(ctx, d, self, m)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil { // the other machines are still better off elsewhere
			failed = append(failed, m.VMName+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		return "", fmt.Errorf("%d of %d machines moved away; still here: %s", len(moves)-len(failed), len(moves), strings.Join(failed, "; "))
	}
	return fmt.Sprintf("%d machines moved away", len(moves)), nil
}

// moveAway moves one machine and waits. Preferences of the placement rules give way ("force");
// the hard ones were checked with the plan and are checked again by the move.
func (a *resilienceAPI) moveAway(ctx context.Context, d *lcmDriver, self string, m lcm.PlannedMove) error {
	var j jobs.Job
	if err := d.call(ctx, self, http.MethodPost, "/api/v1/domains/"+m.VMUUID+"/move", map[string]any{"host": m.TargetHostID, "force": true}, &j); err != nil {
		return err
	}
	for {
		cur, ok := a.s.jobs.Get(j.ID)
		switch {
		case !ok:
			return errors.New("the move is not known any more")
		case cur.State == jobs.Succeeded:
			return nil
		case cur.State == jobs.Failed:
			return errors.New(cur.Message)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (a *resilienceAPI) getEvacuation(w http.ResponseWriter, r *http.Request) {
	p, err := a.planEvacuation(r.Context(), identity(r))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.mu.Lock()
	if j, ok := a.s.jobs.Get(a.job); ok && j.State == jobs.Running {
		p.Job = j.ID
	}
	a.mu.Unlock()
	a.s.writeJSON(w, http.StatusOK, p)
}

func (a *resilienceAPI) startEvacuation(w http.ResponseWriter, r *http.Request) {
	j, err := a.evacuate(r.Context(), identity(r), "Empty this host")
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusAccepted, j)
}

// RunResilience watches the hardware of this host and the applications in its machines.
func (s *Server) RunResilience(ctx context.Context) { s.resilience.Run(ctx) }
