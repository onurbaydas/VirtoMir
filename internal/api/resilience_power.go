package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/ha"
	"github.com/onurbaydas/virtomir/internal/lcm"
	"github.com/onurbaydas/virtomir/internal/resilience/power"
	"github.com/onurbaydas/virtomir/internal/resilience/shared"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Switching hosts off that have nothing to do, and on again (ADR-0098). Every host says for
// itself what keeps it on; the coordinator, which always stays on, decides for the cluster.

const powerEvery = time.Minute

type powerAPI struct {
	s    *Server
	book *shared.Doc[power.Book]

	// How this host is looked at and switched off. run stays nil until Run: only the daemon
	// itself may ever switch a host off.
	run   func(ctx context.Context, name string, args ...string) (string, error)
	cards func() []power.Card
	arm   func([]power.Card) error
	send  func([]power.Card) error
	fence func(context.Context, ha.FenceAgent, ha.FenceAction) (ha.FenceResult, error)
	boot  func() string
	poll  time.Duration

	mu    sync.Mutex
	idle  time.Time // since when nothing keeps this host on
	going bool      // it is being switched off
}

func newPowerAPI(s *Server, path string) *powerAPI {
	a := &powerAPI{s: s, cards: power.Cards, arm: power.Arm, send: power.Send, fence: ha.NewFencer().Fence, boot: bootID, poll: 5 * time.Second}
	var err error
	if a.book, err = shared.Open("hosts that are switched off", path, power.CheckBook); err != nil {
		s.log.Warn("host power settings", "err", err)
	}
	if a.book == nil {
		a.book, _ = shared.Open("hosts that are switched off", "", power.CheckBook)
	}
	return a
}

func (a *powerAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/resilience/power", a.get)
	mux.HandleFunc("PUT /api/v1/resilience/power", a.set)
	mux.HandleFunc("GET /api/v1/resilience/power/self", a.getSelf)
	mux.HandleFunc("POST /api/v1/resilience/power/{id}/sleep", a.postSleep)
	mux.HandleFunc("POST /api/v1/resilience/power/{id}/wake", a.postWake)
	mux.HandleFunc("GET /api/v1/cluster/peer/resilience/power", a.peerBook)
	mux.HandleFunc("PUT /api/v1/cluster/peer/resilience/power", a.peerSetBook)
	mux.HandleFunc("POST /api/v1/cluster/peer/resilience/power/packets", a.peerPackets)
}

// Run looks every minute.
func (a *powerAPI) Run(ctx context.Context) {
	a.run = func(ctx context.Context, name string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	t := time.NewTicker(powerEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.tick(ctx, time.Now())
	}
}

func (a *powerAPI) others() []cluster.Node { return a.s.resilience.apps.others() }

func (a *powerAPI) tick(ctx context.Context, now time.Time) {
	others := a.others()
	if len(others) == 0 || !a.sync(ctx, others) {
		return // alone, or nobody answers: this host knows too little to change anything
	}
	self := a.s.cluster.SelfID()
	cards, boot := a.cards(), a.boot()
	back, changed := power.Back(a.book.Get().Hosts[self], boot, now)
	if changed || !slices.Equal(back.Cards, cards) {
		a.change(ctx, func(b *power.Book) error {
			h, woke := power.Back(b.Hosts[self], boot, now)
			if woke {
				b.Changed = now.UTC()
			}
			h.Cards = cards
			b.Hosts[self] = h
			return nil
		})
	}
	book := a.book.Get()
	if !book.Auto {
		a.setIdle(false, now)
		return
	}
	if book.Hosts[self].MaySleep {
		a.setIdle(len(a.blockers(ctx)) == 0, now)
	}
	states := a.states(ctx, drsIdentity)
	if power.Coordinator(states) != self {
		return
	}
	id := auth.Identity{Name: "host power", Role: auth.Admin}
	act := power.Decide(book, states, now)
	if act.Host == "" {
		return
	}
	verb := "wake"
	if act.Sleep {
		verb = "sleep"
	}
	name := a.name(act.Host)
	path := "/api/v1/resilience/power/" + act.Host + "/" + verb
	err := a.s.callHost(ctx, id, self, http.MethodPost, path, nil, nil)
	a.s.log.Info("host power", "action", verb, "host", name, "why", act.Why, "err", err)
	e := activity.Entry{User: id.Name, Method: http.MethodPost, Path: path, Status: http.StatusAccepted, Detail: name + ": " + act.Why}
	if err != nil {
		e.Status, e.Error = http.StatusConflict, err.Error()
	}
	a.s.record(e)
}

func (a *powerAPI) setIdle(idle bool, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case !idle:
		a.idle = time.Time{}
	case a.idle.IsZero():
		a.idle = now.UTC()
	}
}

func (a *powerAPI) name(id string) string {
	if n, ok := a.s.cluster.Member(id); ok {
		return n.Name
	}
	return id
}

// ---- The list all members keep --------------------------------------------------------------

func (a *powerAPI) sync(ctx context.Context, others []cluster.Node) (heard bool) {
	for _, n := range others {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		var e shared.Envelope
		err := a.s.peer(n).Call(c, http.MethodGet, "/api/v1/cluster/peer/resilience/power", nil, &e)
		cancel()
		if err != nil {
			continue
		}
		heard = true
		if _, err := a.book.Adopt(e); err != nil {
			a.s.log.Warn("host power settings", "member", n.Name, "err", err)
		}
	}
	return heard
}

// change edits the list and gives it to the members before it returns: a host about to go
// off could not do that later. told is how many have it.
func (a *powerAPI) change(ctx context.Context, fn func(*power.Book) error) (told int, err error) {
	if _, err := a.book.Change(fn); err != nil {
		return 0, err
	}
	e := a.book.Envelope()
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, n := range a.others() {
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if a.s.peer(n).Call(c, http.MethodPut, "/api/v1/cluster/peer/resilience/power", e, nil) == nil {
				mu.Lock()
				told++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return told, nil
}

func (a *powerAPI) peerBook(w http.ResponseWriter, r *http.Request) {
	if !a.s.notPeer(w, r) {
		a.s.writeJSON(w, http.StatusOK, a.book.Envelope())
	}
}

func (a *powerAPI) peerSetBook(w http.ResponseWriter, r *http.Request) {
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

func (a *powerAPI) peerPackets(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	var b struct {
		Cards []power.Card `json:"cards"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := a.send(b.Cards); err != nil {
		a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- What keeps this host on ----------------------------------------------------------------

func count(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf(many, n)
}

// blockers say why this host cannot be switched off now. What cannot be read counts as one.
func (a *powerAPI) blockers(ctx context.Context) []string {
	out := []string{}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		out = append(out, "its machines cannot be listed: "+err.Error())
	}
	on := 0
	for _, d := range doms {
		if d.State != virt.StateShutoff {
			on++
		}
	}
	if on > 0 {
		out = append(out, count(on, "a machine runs on it", "%d machines run on it"))
	}
	if n := a.s.jobs.Running(); n > 0 {
		out = append(out, count(n, "a job runs on it", "%d jobs run on it"))
	}
	if a.s.schedules != nil {
		n := 0
		for _, x := range a.s.schedules.List("") {
			if x.Enabled && slices.ContainsFunc(doms, func(d virt.Domain) bool { return strings.EqualFold(d.UUID, x.Domain) }) {
				n++
			}
		}
		if n > 0 {
			out = append(out, count(n, "a machine on it has an automatic backup or snapshot", "machines on it have %d automatic backups or snapshots"))
		}
	}
	if a.s.zfsReplicas != nil && len(a.s.zfsReplicas.List()) > 0 {
		out = append(out, "other hosts replicate machines to it")
	}
	if a.s.lcm != nil {
		if _, busy := a.s.lcm.Active(); busy {
			out = append(out, "it runs a rolling upgrade")
		}
	}
	if a.s.engines != nil {
		n := 0
		for _, e := range a.s.engines.Infos(ctx) {
			eng, err := a.s.engines.Engine(e.ID)
			if err != nil {
				continue
			}
			if list, err := eng.Containers(ctx); err == nil {
				for _, c := range list {
					if c.State == "running" || c.State == "paused" || c.State == "restarting" {
						n++
					}
				}
			}
		}
		if n > 0 {
			out = append(out, count(n, "an application container runs on it", "%d application containers run on it"))
		}
	}
	if a.s.hypervisors != nil {
		n := 0
		for _, h := range a.s.hypervisors.Infos(ctx) {
			if h.Address != "" || h.State != "running" { // another server's machines do not need this host
				continue
			}
			hv, err := a.s.hypervisors.Get(h.ID)
			if err != nil {
				continue
			}
			if list, err := hv.Machines(ctx); err == nil {
				for _, m := range list {
					if m.State != "stopped" && m.State != "failed" {
						n++
					}
				}
			}
		}
		if n > 0 {
			out = append(out, count(n, "a machine of another hypervisor runs on it", "%d machines of other hypervisors run on it"))
		}
	}
	if a.run == nil {
		return append(out, "VirtoMir cannot switch this host off")
	}
	units, err := a.run(ctx, "systemctl", "list-units", "--type=service", "--state=active", "--plain", "--no-legend", "--no-pager")
	if err != nil {
		out = append(out, "its services cannot be listed: "+err.Error())
	}
	for _, x := range power.ServicesIn(units) {
		out = append(out, "others may be using "+x+" on it")
	}
	if who, err := a.run(ctx, "who"); err == nil && strings.TrimSpace(who) != "" {
		out = append(out, "somebody is signed in on it")
	}
	return out
}

// ways are how this host could be switched on again.
func (a *powerAPI) ways(id string, cards []power.Card) []string {
	ways := []string{}
	if _, ok := a.bmc(id); ok {
		ways = append(ways, "BMC")
	}
	for _, c := range cards {
		ways = append(ways, "Wake-on-LAN ("+c.Name+")")
	}
	return ways
}

func (a *powerAPI) bmc(id string) (ha.FenceAgent, bool) {
	if a.s.ha == nil {
		return ha.FenceAgent{}, false
	}
	g, ok := a.s.ha.Agent(id)
	g.NodeID = id
	return g, ok && g.Driver != "manual"
}

type powerSelf struct {
	Blockers  []string  `json:"blockers"`
	IdleSince time.Time `json:"idleSince,omitzero"`
}

func (a *powerAPI) self(ctx context.Context) powerSelf {
	p := powerSelf{Blockers: a.blockers(ctx)}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(p.Blockers) == 0 {
		p.IdleSince = a.idle
	}
	return p
}

func (a *powerAPI) getSelf(w http.ResponseWriter, r *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.self(r.Context()))
}

// states asks every member.
func (a *powerAPI) states(ctx context.Context, id auth.Identity) []power.State {
	hosts, _ := a.s.collectClusterPlacements(ctx, id)
	out := make([]power.State, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		out[i] = power.State{ID: h.ID, Name: h.Name, Awake: h.Reachable || h.ID == a.s.cluster.SelfID(), CPUPct: h.CPUPct, MemUsedB: h.MemUsedB, MemTotalB: h.MemTotalB}
		if !out[i].Awake {
			continue
		}
		wg.Go(func() {
			c, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			var p powerSelf
			if err := a.s.callHost(c, id, h.ID, http.MethodGet, "/api/v1/resilience/power/self", nil, &p); err != nil {
				p.Blockers = []string{"it does not say what runs on it: " + err.Error()}
			}
			out[i].Blockers, out[i].IdleSince = p.Blockers, p.IdleSince
		})
	}
	wg.Wait()
	return out
}

// ---- What people see and do -----------------------------------------------------------------

type powerHostView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Self      bool      `json:"self"`
	Awake     bool      `json:"awake"`
	Asleep    bool      `json:"asleep"` // VirtoMir switched it off
	Since     time.Time `json:"since,omitzero"`
	By        string    `json:"by,omitempty"`
	MaySleep  bool      `json:"maySleep"`
	Proven    bool      `json:"proven"`
	Stays     bool      `json:"stays"` // the coordinator is never switched off by itself
	Ways      []string  `json:"ways"`
	Blockers  []string  `json:"blockers"`
	IdleSince time.Time `json:"idleSince,omitzero"`
}

type powerView struct {
	Clustered   bool            `json:"clustered"`
	Auto        bool            `json:"auto"`
	IdleMinutes int             `json:"idleMinutes"`
	Hosts       []powerHostView `json:"hosts"`
}

func (a *powerAPI) view(ctx context.Context, id auth.Identity) powerView {
	b := a.book.Get()
	v := powerView{Auto: b.Auto, IdleMinutes: b.IdleMinutes, Hosts: []powerHostView{}}
	if len(a.others()) == 0 {
		return v
	}
	v.Clustered = true
	states := a.states(ctx, id)
	lead := power.Coordinator(states)
	for _, s := range states {
		h := b.Hosts[s.ID]
		x := powerHostView{ID: s.ID, Name: s.Name, Self: s.ID == a.s.cluster.SelfID(), Awake: s.Awake, Asleep: h.Asleep && !s.Awake, MaySleep: h.MaySleep,
			Proven: h.Proven, Stays: s.ID == lead, Ways: a.ways(s.ID, h.Cards), Blockers: s.Blockers, IdleSince: s.IdleSince}
		if x.Asleep {
			x.Since, x.By = h.Since, h.By
		}
		if x.Blockers == nil {
			x.Blockers = []string{}
		}
		if s.Awake && len(x.Ways) == 0 {
			x.Blockers = append(x.Blockers, noWay)
		}
		v.Hosts = append(v.Hosts, x)
	}
	slices.SortFunc(v.Hosts, func(x, y powerHostView) int { return strings.Compare(x.Name, y.Name) })
	return v
}

const noWay = "nothing could switch it on again: it has no BMC set up under High availability and no network card with Wake-on-LAN"

func (a *powerAPI) get(w http.ResponseWriter, r *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.view(r.Context(), identity(r)))
}

func (a *powerAPI) set(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Auto        bool     `json:"auto"`
		IdleMinutes int      `json:"idleMinutes"`
		MaySleep    []string `json:"maySleep"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	if len(a.others()) == 0 {
		a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": "this host is not in a cluster: nothing could switch it on again"})
		return
	}
	for _, id := range b.MaySleep {
		if _, ok := a.s.cluster.Member(id); !ok {
			a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": id + " is not a member of this cluster"})
			return
		}
	}
	members, _ := a.s.cluster.Members()
	_, err := a.change(r.Context(), func(x *power.Book) error {
		x.Auto, x.IdleMinutes = b.Auto, b.IdleMinutes
		for id := range x.Hosts { // members that left
			if !slices.ContainsFunc(members, func(n cluster.Node) bool { return n.ID == id }) {
				delete(x.Hosts, id)
			}
		}
		for _, n := range members {
			h := x.Hosts[n.ID]
			h.MaySleep = slices.Contains(b.MaySleep, n.ID)
			x.Hosts[n.ID] = h
		}
		return nil
	})
	switch {
	case errors.Is(err, shared.ErrInvalid):
		a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	case err != nil:
		a.s.writeError(w, err)
	default:
		a.s.writeJSON(w, http.StatusOK, a.view(r.Context(), identity(r)))
	}
}

// member answers 404 for anything that is not one.
func (a *powerAPI) member(w http.ResponseWriter, id string) (cluster.Node, bool) {
	if a.s.noCluster(w) {
		return cluster.Node{}, false
	}
	n, ok := a.s.cluster.Member(id)
	if !ok {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such member of this cluster"})
	}
	return n, ok
}

func (a *powerAPI) postSleep(w http.ResponseWriter, r *http.Request) {
	n, ok := a.member(w, r.PathValue("id"))
	if !ok {
		return
	}
	id := identity(r)
	var err error
	if n.ID == a.s.cluster.SelfID() {
		err = a.sleep(r.Context(), id)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		err = a.s.callHost(ctx, id, n.ID, http.MethodPost, "/api/v1/resilience/power/"+n.ID+"/sleep", nil, nil)
	}
	var st *cluster.StatusError
	switch {
	case errors.As(err, &st):
		a.s.writeJSON(w, st.Code, map[string]string{"error": st.Message})
	case err != nil:
		a.s.writeError(w, err)
	default:
		a.s.writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	}
}

// sleep switches this host off, unless anything speaks against it.
func (a *powerAPI) sleep(ctx context.Context, id auth.Identity) (err error) {
	no := func(msg string) error { return &httpError{http.StatusConflict, a.s.hostName + " stays on: " + msg} }
	a.mu.Lock()
	if a.going {
		a.mu.Unlock()
		return no("it is being switched off already")
	}
	a.going = true
	a.mu.Unlock()
	defer func() {
		if err != nil {
			a.mu.Lock()
			a.going = false
			a.mu.Unlock()
		}
	}()
	others := a.others()
	if len(others) == 0 {
		return no("it is in no cluster, so nothing could switch it on again")
	}
	if why := a.blockers(ctx); len(why) > 0 {
		return no(strings.Join(why, "; "))
	}
	self := a.s.cluster.SelfID()
	cards := a.cards()
	_, hasBMC := a.bmc(self)
	if len(cards) == 0 && !hasBMC {
		return no(noWay)
	}
	if !a.sync(ctx, others) {
		return no("no other member answers, so nobody could switch it on again")
	}
	var up []string
	for _, n := range others {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		if h, err := a.s.peer(n).Hello(c); err == nil && h.ID == n.ID {
			up = append(up, n.ID)
			if slices.Contains(h.Maintenance, self) || len(h.Maintenance) > 0 {
				cancel()
				return no("a rolling upgrade is under way")
			}
		}
		cancel()
	}
	haOn, votes, witness := (&lcmDriver{s: a.s, id: id}).Quorum(ctx)
	if ok, why := lcm.QuorumSafeWithout(up, self, haOn, votes, witness); !ok {
		return no(why)
	}
	if len(cards) > 0 {
		if err := a.arm(cards); err != nil && !hasBMC {
			return no("its network card cannot be told to wake it: " + err.Error())
		}
	}
	boot := a.boot()
	told, err := a.change(ctx, func(b *power.Book) error {
		h := b.Hosts[self]
		h.Asleep, h.Since, h.By, h.Boot, h.Cards, h.WakeAsked = true, time.Now().UTC(), id.Name, boot, cards, time.Time{}
		b.Hosts[self], b.Changed = h, time.Now().UTC()
		return nil
	})
	if err != nil {
		return err
	}
	if told == 0 {
		a.stayed(ctx)
		return no("no other member could note that it is off")
	}
	go a.off(context.WithoutCancel(ctx))
	return nil
}

// off waits for the answer to reach the browser, looks once more and switches off.
func (a *powerAPI) off(ctx context.Context) {
	time.Sleep(a.poll / 2)
	var err error
	if why := a.blockers(ctx); len(why) > 0 {
		err = errors.New(strings.Join(why, "; "))
	} else {
		_, err = a.run(ctx, "systemctl", "--no-ask-password", "poweroff")
	}
	if err == nil {
		return // going stays set: nothing new is begun in the last seconds
	}
	a.s.log.Warn("this host was not switched off", "err", err)
	a.stayed(ctx)
	a.mu.Lock()
	a.going = false
	a.mu.Unlock()
}

// stayed takes the mark away again.
func (a *powerAPI) stayed(ctx context.Context) {
	self := a.s.cluster.SelfID()
	if _, err := a.change(ctx, func(b *power.Book) error {
		h := b.Hosts[self]
		h.Asleep, h.By = false, ""
		b.Hosts[self] = h
		return nil
	}); err != nil {
		a.s.log.Warn("host power settings", "err", err)
	}
}

func (a *powerAPI) postWake(w http.ResponseWriter, r *http.Request) {
	n, ok := a.member(w, r.PathValue("id"))
	if !ok {
		return
	}
	fail := func(msg string) { a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": msg}) }
	if n.ID == a.s.cluster.SelfID() || a.answers(r.Context(), n) {
		fail(n.Name + " is on")
		return
	}
	cards := a.book.Get().Hosts[n.ID].Cards
	if len(a.ways(n.ID, cards)) == 0 {
		fail(n.Name + " cannot be switched on from here: " + noWay)
		return
	}
	if _, err := a.change(r.Context(), func(b *power.Book) error {
		h := b.Hosts[n.ID]
		h.WakeAsked = time.Now().UTC()
		b.Hosts[n.ID], b.Changed = h, h.WakeAsked
		return nil
	}); err != nil {
		a.s.writeError(w, err)
		return
	}
	job := a.s.jobs.Start("wake-host", "Switch "+n.Name+" on", func(ctx context.Context, report func(string)) (string, error) {
		return a.wake(ctx, n, cards, report)
	})
	a.s.writeJSON(w, http.StatusAccepted, job)
}

func (a *powerAPI) answers(ctx context.Context, n cluster.Node) bool {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	h, err := a.s.peer(n).Hello(c)
	return err == nil && h.ID == n.ID
}

// wake tries every way, the packets again and again, until the host answers.
func (a *powerAPI) wake(ctx context.Context, n cluster.Node, cards []power.Card, report func(string)) (string, error) {
	var tried []string
	if agent, ok := a.bmc(n.ID); ok {
		report("Asking its BMC…")
		if _, err := a.fence(ctx, agent, ha.FenceOn); err != nil {
			tried = append(tried, "its BMC: "+err.Error())
		} else {
			tried = append(tried, "its BMC took the order")
		}
	}
	report("Waiting for " + n.Name + " to start…")
	start := time.Now()
	for try := 0; time.Since(start) < power.WakeTimeout; try++ {
		if len(cards) > 0 && try%6 == 0 {
			if err := a.packets(ctx, n.ID, cards); err != nil && try == 0 {
				tried = append(tried, "Wake-on-LAN: "+err.Error())
			} else if try == 0 {
				tried = append(tried, "wake-up packets were sent")
			}
		}
		if a.answers(ctx, n) {
			return n.Name + " is on", nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(a.poll):
		}
	}
	return "", fmt.Errorf("%s did not answer within %s (%s). Look at its screen; Wake-on-LAN often has to be allowed in the firmware setup", n.Name, power.WakeTimeout, strings.Join(tried, "; "))
}

// packets are sent by every member that is on: one of them may share a network with it.
func (a *powerAPI) packets(ctx context.Context, id string, cards []power.Card) error {
	err := a.send(cards)
	for _, n := range a.others() {
		if n.ID == id {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		if a.s.peer(n).Call(c, http.MethodPost, "/api/v1/cluster/peer/resilience/power/packets", map[string]any{"cards": cards}, nil) == nil {
			err = nil
		}
		cancel()
	}
	return err
}
