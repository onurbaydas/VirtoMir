package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/resilience/apps"
	"github.com/onurbaydas/virtomir/internal/resilience/shared"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Application checks: every host checks the machines that run on it. The checks are the same
// on all members, so they go on where a machine moves to.

type appsAPI struct {
	s    *Server
	book *shared.Doc[apps.Book]

	mu     sync.Mutex
	states map[string]*apps.State
	busy   map[string]bool
	synced time.Time
}

func newAppsAPI(s *Server, path string) *appsAPI {
	a := &appsAPI{s: s, states: map[string]*apps.State{}, busy: map[string]bool{}}
	var err error
	if a.book, err = shared.Open("application checks", path, apps.CheckBook); err != nil {
		s.log.Warn("application checks", "err", err)
	}
	if a.book == nil {
		a.book, _ = shared.Open("application checks", "", apps.CheckBook)
	}
	a.book.OnChange(func(e shared.Envelope) { go a.push(e) })
	return a
}

func (a *appsAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/domains/{uuid}/app-checks", a.getAppChecks)
	mux.HandleFunc("PUT /api/v1/domains/{uuid}/app-checks", a.setAppChecks)
	mux.HandleFunc("DELETE /api/v1/domains/{uuid}/app-checks", a.deleteAppChecks)
	mux.HandleFunc("GET /api/v1/resilience/apps", a.listAppStates)
	mux.HandleFunc("GET /api/v1/cluster/peer/resilience/apps", a.peerAppChecks)
	mux.HandleFunc("PUT /api/v1/cluster/peer/resilience/apps", a.peerSetAppChecks)
}

// ---- Between members ------------------------------------------------------------------------

func (a *appsAPI) others() []cluster.Node {
	if a.s.cluster == nil || !a.s.cluster.Clustered() {
		return nil
	}
	members, _ := a.s.cluster.Members()
	out := members[:0:0]
	for _, n := range members {
		if n.ID != a.s.cluster.SelfID() {
			out = append(out, n)
		}
	}
	return out
}

func (a *appsAPI) push(e shared.Envelope) {
	for _, n := range a.others() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := a.s.peer(n).Call(ctx, http.MethodPut, "/api/v1/cluster/peer/resilience/apps", e, nil); err != nil {
			a.s.log.Debug("application checks not copied to a member", "member", n.Name, "err", err)
		}
		cancel()
	}
}

// sync takes over newer checks from the members (one that was down catches up).
func (a *appsAPI) sync(ctx context.Context) {
	for _, n := range a.others() {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		var e shared.Envelope
		err := a.s.peer(n).Call(c, http.MethodGet, "/api/v1/cluster/peer/resilience/apps", nil, &e)
		cancel()
		if err != nil {
			continue
		}
		if _, err := a.book.Adopt(e); err != nil {
			a.s.log.Warn("application checks", "member", n.Name, "err", err)
		}
	}
}

func (a *appsAPI) peerAppChecks(w http.ResponseWriter, r *http.Request) {
	if !a.s.notPeer(w, r) {
		a.s.writeJSON(w, http.StatusOK, a.book.Envelope())
	}
}

func (a *appsAPI) peerSetAppChecks(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	var e shared.Envelope
	if !a.s.decode(w, r, &e) {
		return
	}
	if _, err := a.book.Adopt(e); err != nil {
		a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Checking -------------------------------------------------------------------------------

// addresser and execer are parts of the backend; without them the checks are "unknown".
type addresser interface {
	MachineAddresses(ctx context.Context) ([]virt.MachineAddresses, error)
}

func (a *appsAPI) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.pass(ctx, time.Now())
		}
	}
}

// pass starts the checks that are due.
func (a *appsAPI) pass(ctx context.Context, now time.Time) {
	if now.Sub(a.synced) > time.Minute {
		a.synced = now
		a.sync(ctx)
	}
	watches := a.book.Get().Watches
	if len(watches) == 0 {
		return
	}
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		return // libvirt away: nothing is known, so nothing is done
	}
	here := map[string]virt.Domain{}
	for _, d := range doms {
		here[strings.ToLower(d.UUID)] = d
	}
	var due []apps.Watch
	a.mu.Lock()
	for id := range a.states {
		if _, ok := here[id]; !ok || !watches[id].Enabled {
			delete(a.states, id)
		}
	}
	for id, w := range watches {
		if _, ok := here[id]; !ok || !w.Enabled || a.busy[id] {
			continue
		}
		st := a.states[id]
		if st == nil { // new here (moved, or this daemon started): let it settle first
			st = &apps.State{Until: now.Add(time.Duration(w.BootSec) * time.Second)}
			a.states[id] = st
		}
		if now.Sub(st.At) >= time.Duration(w.EverySec)*time.Second {
			a.busy[id] = true
			due = append(due, w)
		}
	}
	a.mu.Unlock()
	if len(due) == 0 {
		return
	}
	addrs := map[string][]netip.Addr{}
	if m, ok := a.s.backend.(addresser); ok {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		if list, err := m.MachineAddresses(c); err == nil {
			for _, x := range list {
				for _, nic := range x.NICs {
					addrs[strings.ToLower(x.UUID)] = append(addrs[strings.ToLower(x.UUID)], nic.Addresses...)
				}
			}
		}
		cancel()
	}
	for _, w := range due {
		go func() {
			defer func() {
				a.mu.Lock()
				delete(a.busy, w.UUID)
				a.mu.Unlock()
			}()
			a.check(ctx, w, here[w.UUID], here, addrs[w.UUID])
		}()
	}
}

func (a *appsAPI) guest(uuid string) apps.Guest {
	return func(ctx context.Context, argv []string) (int, string, error) {
		g, ok := a.s.backend.(GuestExecer)
		if !ok || a.s.guestExecOff {
			return 0, "", errors.New("running programs in machines is switched off on this host")
		}
		r, err := g.GuestExec(ctx, uuid, argv)
		return r.ExitCode, r.Stdout, err
	}
}

// quiet says why nothing may be done to a machine now ("" = it may).
func (a *appsAPI) quiet(w apps.Watch, d virt.Domain, here map[string]virt.Domain) string {
	if d.State != virt.StateRunning && d.State != virt.StateBlocked {
		return "the machine is " + string(d.State)
	}
	if a.s.lcm != nil {
		if _, on := a.s.lcm.Active(); on {
			return "a rolling upgrade is running"
		}
	}
	// Backups, snapshots, moves and copies do not say which machine they are of: any of them
	// on this host holds the reactions back.
	for _, j := range a.s.jobs.List() {
		if j.State != jobs.Running {
			continue
		}
		switch j.Kind {
		case "backup", "restore", "snapshot", "migrate", "move", "clone", "disk-move", "disk-sparsify", "evacuate", "export", "template":
			return "a job is running: " + j.Title
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range w.DependsOn {
		if x, ok := here[id]; ok && x.State != virt.StateRunning && x.State != virt.StateBlocked {
			return "it waits for " + x.Name + ", which is not running"
		}
		if st := a.states[id]; st != nil && (st.Health == "down" || st.Health == "failing") {
			return "it waits for " + here[id].Name + ", whose application is down"
		}
	}
	return ""
}

func (a *appsAPI) check(ctx context.Context, w apps.Watch, d virt.Domain, here map[string]virt.Domain, addrs []netip.Addr) {
	why := a.quiet(w, d, here)
	results := []apps.Result{}
	if why == "" {
		for _, c := range w.Checks {
			results = append(results, apps.Probe(ctx, c, addrs, a.guest(w.UUID)))
		}
		if ctx.Err() != nil {
			return
		}
		why = a.quiet(w, d, here) // a backup may have begun meanwhile
	}
	a.mu.Lock()
	st := a.states[w.UUID]
	if st == nil {
		a.mu.Unlock()
		return
	}
	step := st.Next(w, results, why, time.Now())
	note := st.Note
	a.mu.Unlock()
	if step == apps.None {
		return
	}
	if step != apps.GiveUp {
		// Counted before it is done: a crash in between must not forget it.
		if _, err := a.book.Change(func(b *apps.Book) error {
			x, ok := b.Watches[w.UUID]
			if !ok || !x.Enabled {
				return errors.New("the checks were switched off")
			}
			x.Did(step, time.Now())
			b.Watches[w.UUID] = x
			return nil
		}); err != nil {
			a.s.log.Warn("application checks: nothing done", "machine", d.Name, "err", err)
			return
		}
	}
	err := a.react(ctx, step, w, d)
	what := map[apps.Step]string{apps.RestartService: "its service " + w.Service + " was restarted", apps.RestartMachine: "the machine was restarted",
		apps.Move: "it is being moved to another host", apps.GiveUp: "nothing more is tried, somebody has to look at it"}[step]
	msg := fmt.Sprintf("%s does not work (%s): %s.", d.Name, note, what)
	status := http.StatusOK
	if err != nil {
		status = http.StatusBadGateway
		msg = fmt.Sprintf("%s does not work (%s), and the step %q failed: %v", d.Name, note, step, err)
	}
	a.s.record(activity.Entry{User: "application checks", Method: "AUTO", Path: "/api/v1/domains/" + w.UUID + "/app-checks", Status: status, Detail: msg})
	if a.s.alerts != nil {
		go a.s.alerts.Notice("Application in "+d.Name, msg)
	}
}

func (a *appsAPI) react(ctx context.Context, step apps.Step, w apps.Watch, d virt.Domain) error {
	switch step {
	case apps.RestartService:
		c, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		return apps.Restart(c, a.guest(w.UUID), w.Service)
	case apps.RestartMachine:
		return a.s.backend.DomainAction(w.UUID, virt.ActionReboot)
	case apps.Move:
		return a.moveElsewhere(ctx, w.UUID, d)
	}
	return nil
}

// moveElsewhere moves the machine to the member with the most free memory that takes it.
func (a *appsAPI) moveElsewhere(ctx context.Context, uuid string, d virt.Domain) error {
	drv := &lcmDriver{s: a.s, id: auth.Identity{Name: "application checks", Role: auth.Admin}}
	best, most := cluster.Node{}, int64(d.MaxMemoryKiB)
	for _, n := range a.others() {
		free, err := drv.FreeMemory(ctx, n.ID)
		if err != nil || free < most {
			continue
		}
		if hard, _, err := drv.CheckPlacement(ctx, uuid, n.ID); err == nil && len(hard) == 0 {
			best, most = n, free
		}
	}
	if best.ID == "" {
		return errors.New("no other host has room for it")
	}
	return drv.call(ctx, a.s.cluster.SelfID(), http.MethodPost, "/api/v1/domains/"+uuid+"/move", map[string]any{"host": best.ID, "force": true}, nil)
}

// ---- People ---------------------------------------------------------------------------------

type appChecksView struct {
	Watch *apps.Watch `json:"watch"` // null: nothing is checked
	State *apps.State `json:"state"` // null: not looked yet
	// Clustered: there is another host to move to.
	Clustered bool `json:"clustered"`
}

func (a *appsAPI) viewOf(uuid string) appChecksView {
	v := appChecksView{Clustered: len(a.others()) > 0}
	if w, ok := a.book.Get().Watches[uuid]; ok {
		v.Watch = &w
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if st := a.states[uuid]; st != nil && !st.At.IsZero() {
		c := *st
		v.State = &c
	}
	return v
}

func (a *appsAPI) getAppChecks(w http.ResponseWriter, r *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.viewOf(strings.ToLower(r.PathValue("uuid"))))
}

func (a *appsAPI) setAppChecks(w http.ResponseWriter, r *http.Request) {
	var b apps.Watch
	if !a.s.decode(w, r, &b) {
		return
	}
	id := strings.ToLower(r.PathValue("uuid"))
	if _, err := a.s.backend.DomainDetail(id); err != nil {
		a.s.writeError(w, err)
		return
	}
	b.UUID = id
	_, err := a.book.Change(func(book *apps.Book) error {
		b.Done = book.Watches[id].Done // people do not write the record of what was done
		book.Watches[id] = b
		return nil
	})
	if errors.Is(err, shared.ErrInvalid) {
		a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.mu.Lock()
	delete(a.states, id) // new checks start over, also after giving up
	a.mu.Unlock()
	a.s.writeJSON(w, http.StatusOK, a.viewOf(id))
}

func (a *appsAPI) deleteAppChecks(w http.ResponseWriter, r *http.Request) {
	id := strings.ToLower(r.PathValue("uuid"))
	if _, err := a.book.Change(func(b *apps.Book) error { delete(b.Watches, id); return nil }); err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listAppStates is the state of every watched machine on this host.
func (a *appsAPI) listAppStates(w http.ResponseWriter, _ *http.Request) {
	out := map[string]apps.State{}
	a.mu.Lock()
	for id, st := range a.states {
		out[id] = *st
	}
	a.mu.Unlock()
	a.s.writeJSON(w, http.StatusOK, map[string]any{"machines": out})
}
