package api

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/connect"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/standby"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// A cloud account as the second site (internal/standby): copies of machines that are started
// there, and extra machines while this host is busy. Admins only: both spend money.

type standbyAPI struct {
	s    *Server
	svc  *standby.Service
	load *LiveLoad
}

func newStandbyAPI(s *Server, dir string, load *LiveLoad) *standbyAPI {
	a := &standbyAPI{s: s, load: load}
	svc, err := standby.Open(dir, standbyHost{a}, s.log)
	if err != nil {
		s.log.Warn("cloud standby: what was kept could not be read", "err", err)
	}
	a.svc = svc
	return a
}

// RunStandby sends copies and makes extra machines.
func (s *Server) RunStandby(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.standby.svc.RunOverflow(ctx)
	}()
	s.standby.svc.RunCopies(ctx)
	<-done
}

// LiveLoad remembers how busy the host and its machines are.
type LiveLoad struct {
	mu   sync.Mutex
	last live.Snapshot
}

// Observe takes a sample of the live view.
func (l *LiveLoad) Observe(s live.Snapshot) {
	l.mu.Lock()
	l.last = s
	l.mu.Unlock()
}

// Of these machines on average (those that run), or of the host when there are none. Nothing is
// known without a fresh sample.
func (l *LiveLoad) Of(machines []string) (standby.Load, bool) {
	if l == nil {
		return standby.Load{}, false
	}
	l.mu.Lock()
	s := l.last
	l.mu.Unlock()
	if !s.Connected || time.Since(s.Time) > time.Minute {
		return standby.Load{}, false
	}
	share := func(used, all uint64) float64 {
		if all == 0 {
			return 0
		}
		return 100 * float64(used) / float64(all)
	}
	if len(machines) == 0 {
		return standby.Load{CPU: s.Host.CPUPercent, Memory: share(s.Host.MemUsedKiB, s.Host.MemTotalKiB)}, true
	}
	var sum standby.Load
	n := 0
	for _, d := range s.Domains {
		if d.State != virt.StateRunning || !slices.ContainsFunc(machines, func(m string) bool { return strings.EqualFold(m, d.UUID) }) {
			continue
		}
		n++
		sum.CPU += d.CPUPercent
		sum.Memory += share(d.GuestMemUsedKiB, d.GuestMemTotalKiB)
	}
	if n == 0 {
		return sum, false
	}
	return standby.Load{CPU: sum.CPU / float64(n), Memory: sum.Memory / float64(n)}, true
}

type standbyHost struct{ a *standbyAPI }

func (h standbyHost) Machine(uuid string) (standby.Machine, error) {
	d, err := h.a.s.backend.DomainDetail(uuid)
	if err != nil {
		return standby.Machine{}, err
	}
	return standby.Machine{UUID: d.UUID, Name: d.Name, VCPUs: d.VCPUs, MemoryMiB: d.MaxMemoryKiB >> 10, Arch: d.System.Arch}, nil
}

func (h standbyHost) Read(ctx context.Context, uuid string, f func(imports.Outgoing) error) error {
	from, ok := h.a.s.backend.(MachineReader)
	if !ok {
		return &httpError{http.StatusNotImplemented, "copying machines to a cloud is not available"}
	}
	return from.ReadMachine(ctx, uuid, func(m virt.MachineContents) error { return f(outgoing(m)) })
}

func (h standbyHost) Account(name string) (imports.Cloud, bool) {
	if h.a.s.clouds == nil {
		return imports.Cloud{}, false
	}
	return h.a.s.clouds.Get(name)
}

func (h standbyHost) Load(machines []string) (standby.Load, bool) { return h.a.load.Of(machines) }

// Join changes a service of the load balancer (internal/connect). One that was deleted has
// nothing to be taken out of.
func (h standbyHost) Join(ctx context.Context, service, address string, port int, in bool) error {
	m := h.a.s.connect.m
	var svc *connect.Service
	for _, x := range m.State().Services {
		if x.ID == service {
			svc = &x
			break
		}
	}
	if svc == nil {
		if !in {
			return nil
		}
		return &httpError{http.StatusNotFound, "the service the machines should work for is not there any more"}
	}
	same := func(b connect.Backend) bool { return b.Address == address && b.Port == port }
	if slices.ContainsFunc(svc.Backends, same) == in {
		return nil
	}
	if in {
		svc.Backends = append(svc.Backends, connect.Backend{Address: address, Port: port})
	} else {
		svc.Backends = slices.DeleteFunc(svc.Backends, same)
	}
	return m.SaveService(ctx, *svc, io.Discard)
}

func (h standbyHost) Changed(account string) {
	if c, ok := h.Account(account); ok && h.a.s.hypervisors != nil {
		h.a.s.hypervisors.CloudsChanged(c.Name, c.Kind)
	}
}

func (h standbyHost) Notice(subject, message string) {
	if h.a.s.alerts != nil {
		h.a.s.alerts.Notice(subject, message)
	}
}

func (a *standbyAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/standby", a.showStandby)
	mux.HandleFunc("PUT /api/v1/standby/plans/{uuid}", a.savePlan)
	mux.named("DELETE /api/v1/standby/plans/{uuid}", "deleteStandbyPlan", a.job("Delete the copies in the cloud of ", a.svc.DeletePlan))
	mux.named("POST /api/v1/standby/plans/{uuid}/copy", "copyToStandby", a.job("Copy to the cloud: ", a.svc.CopyNow))
	mux.named("POST /api/v1/standby/plans/{uuid}/end", "endStandby", a.job("Delete in the cloud: ", a.svc.End))
	mux.HandleFunc("POST /api/v1/standby/plans/{uuid}/start", a.startStandby)
	mux.HandleFunc("PUT /api/v1/standby/rules", a.saveRule)
	mux.HandleFunc("DELETE /api/v1/standby/rules/{id}", a.deleteRule)
}

// standbyAccount is a cloud account to choose.
type standbyAccount struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Copies: machines can be copied there.
	Copies bool `json:"copies"`
	// Platform is the account among the hypervisors, whose options a rule chooses from.
	Platform string `json:"platform"`
}

func (a *standbyAPI) showStandby(w http.ResponseWriter, _ *http.Request) {
	accounts, services := []standbyAccount{}, []map[string]string{}
	if a.s.clouds != nil {
		for _, c := range a.s.clouds.List() {
			accounts = append(accounts, standbyAccount{Name: c.Name, Kind: c.Kind, Copies: c.Copies(), Platform: hypervisors.CloudID(c)})
		}
	}
	if a.s.connect != nil {
		for _, x := range a.s.connect.m.State().Services {
			services = append(services, map[string]string{"id": x.ID, "name": x.Name})
		}
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"plans": a.svc.Plans(), "rules": a.svc.Rules(), "accounts": accounts, "services": services})
}

func (a *standbyAPI) savePlan(w http.ResponseWriter, r *http.Request) {
	var p standby.Plan
	if !a.s.decode(w, r, &p) {
		return
	}
	p.Machine = r.PathValue("uuid")
	if err := a.svc.SavePlan(p); err != nil {
		a.s.writeError(w, err)
		return
	}
	a.showStandby(w, r)
}

func (a *standbyAPI) job(title string, do func(context.Context, string, func(string)) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := a.svc.Plan(r.PathValue("uuid"))
		if err != nil {
			a.s.writeError(w, err)
			return
		}
		noteDetail(r, p.Name)
		a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("standby", title+p.Name, func(ctx context.Context, report func(string)) (string, error) {
			return "", do(ctx, p.Machine, report)
		}))
	}
}

// startStandby starts the copy the body names ("": the newest); the job's result is its address.
func (a *standbyAPI) startStandby(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Image string `json:"image"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	a.job("Start in the cloud: ", func(ctx context.Context, uuid string, report func(string)) error {
		_, err := a.svc.Start(ctx, uuid, b.Image, report)
		return err
	})(w, r)
}

func (a *standbyAPI) saveRule(w http.ResponseWriter, r *http.Request) {
	var x standby.Rule
	if !a.s.decode(w, r, &x) {
		return
	}
	x, err := a.svc.SaveRule(x)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, x.Name)
	a.s.writeJSON(w, http.StatusOK, x)
}

func (a *standbyAPI) deleteRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("standby", "Delete a rule and its machines in the cloud", func(ctx context.Context, report func(string)) (string, error) {
		return "", a.svc.DeleteRule(ctx, id, report)
	}))
}
