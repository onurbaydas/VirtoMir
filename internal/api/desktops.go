package api

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/desktops"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Pools of desktops (internal/desktops). Admins make them on the host that has the template;
// who may have a desktop is a permission on the pool, and whoever has one may open its screen.
// Everybody sees the pools of all members in one list.

type desktopsAPI struct {
	s   *Server
	svc *desktops.Service
}

func newDesktopsAPI(s *Server, dir string) *desktopsAPI {
	svc, err := desktops.Open(dir, desktopHost{s}, s.log)
	if err != nil {
		s.log.Warn("desktop pools: what was kept could not be read", "err", err)
	}
	return &desktopsAPI{s, svc}
}

// RunDesktops keeps the pools filled.
func (s *Server) RunDesktops(ctx context.Context) { s.desktops.svc.Run(ctx) }

// screenOpen counts an open screen of a desktop until the returned function is called.
func (s *Server) screenOpen(uuid string) func() {
	if s.desktops == nil {
		return func() {}
	}
	return s.desktops.svc.Opened(uuid)
}

type desktopHost struct{ s *Server }

func (h desktopHost) Machines() ([]desktops.Machine, error) {
	ds, err := h.s.backend.ListDomains()
	if err != nil {
		return nil, err
	}
	out := make([]desktops.Machine, 0, len(ds))
	for _, d := range ds {
		out = append(out, desktops.Machine{UUID: d.UUID, Name: d.Name, Running: d.State == virt.StateRunning, Off: d.State == virt.StateShutoff,
			Template: d.Template, LinkedFrom: d.LinkedFrom, VCPUs: d.VCPUs, MemoryMiB: d.MaxMemoryKiB >> 10})
	}
	return out, nil
}

func (h desktopHost) Make(ctx context.Context, template, name string, vcpus int, memoryMiB uint64) (string, error) {
	t, ok := h.s.backend.(Templater)
	if !ok {
		return "", &httpError{http.StatusNotImplemented, "templates are not available"}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	defer h.s.live.Refresh()
	return t.Deploy(ctx, template, virt.DeploySpec{Name: name, Linked: true, Start: true, VCPUs: vcpus, MemoryMiB: memoryMiB}, func(string) {})
}

func (h desktopHost) Start(uuid string) error { return h.act(uuid, virt.ActionStart) }

func (h desktopHost) Shutdown(uuid string) error { return h.act(uuid, virt.ActionShutdown) }

func (h desktopHost) act(uuid string, a virt.Action) error {
	defer h.s.live.Refresh()
	return h.s.backend.DomainAction(uuid, a)
}

// Delete pulls the plug first: what is on a desktop that is given back is thrown away.
func (h desktopHost) Delete(uuid string) error {
	d, err := h.s.backend.DomainDetail(uuid)
	if err != nil {
		return err
	}
	if d.State != virt.StateShutoff {
		if err := h.act(uuid, virt.ActionForceOff); err != nil {
			return err
		}
	}
	defer h.s.live.Refresh()
	_, err = h.s.deleteMachine(context.Background(), uuid, true)
	return err
}

func (h desktopHost) MemoryMiB() uint64 {
	m, _ := h.s.hostSize()
	return uint64(max(0, m))
}

func (a *desktopsAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/desktops/pools", a.listDesktopPools)
	mux.HandleFunc("POST /api/v1/desktops/pools", a.addDesktopPool)
	mux.HandleFunc("PUT /api/v1/desktops/pools/{id}", a.changeDesktopPool)
	mux.HandleFunc("DELETE /api/v1/desktops/pools/{id}", a.deleteDesktopPool)
	mux.HandleFunc("DELETE /api/v1/desktops/machines/{uuid}", a.takeDesktop)
	mux.HandleFunc("GET /api/v1/desktops/mine", a.myDesktops)
	mux.HandleFunc("POST /api/v1/desktops/mine/{pool}", a.claimDesktop)
	mux.HandleFunc("POST /api/v1/desktops/mine/{pool}/restart", a.restartDesktop)
	mux.HandleFunc("DELETE /api/v1/desktops/mine/{pool}", a.returnDesktop)
}

func (a *desktopsAPI) listDesktopPools(w http.ResponseWriter, _ *http.Request) {
	type row struct {
		desktops.Info
		// Object is what a permission on the pool names.
		Object perm.Object `json:"object"`
	}
	out := []row{}
	for _, p := range a.svc.Pools() {
		o := a.poolObject(p.ID)
		o.Name = p.Name
		out = append(out, row{p, o})
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"pools": out})
}

func (a *desktopsAPI) save(w http.ResponseWriter, r *http.Request, id string) {
	var p desktops.Pool
	if !a.s.decode(w, r, &p) {
		return
	}
	status := http.StatusCreated
	if id != "" {
		p.ID, status = id, http.StatusOK
	}
	p, err := a.svc.Save(p, id == "")
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, status, p)
}

func (a *desktopsAPI) addDesktopPool(w http.ResponseWriter, r *http.Request) { a.save(w, r, "") }
func (a *desktopsAPI) changeDesktopPool(w http.ResponseWriter, r *http.Request) {
	a.save(w, r, r.PathValue("id"))
}

func (a *desktopsAPI) deleteDesktopPool(w http.ResponseWriter, r *http.Request) {
	p, err := a.svc.Pool(r.PathValue("id"))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.dropGrants(r, p.ID)
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("desktops", "Delete the desktops of "+p.Name, func(ctx context.Context, report func(string)) (string, error) {
		return "", a.svc.Delete(ctx, p.ID, report)
	}))
}

// dropGrants takes the permissions on a pool away with it: a later pool may be called the same.
func (a *desktopsAPI) dropGrants(r *http.Request, pool string) {
	if a.s.perms == nil {
		return
	}
	o := a.poolObject(pool)
	for _, g := range a.s.perms.List() {
		if g.Object.Kind != o.Kind || g.Object.ID != o.ID {
			continue
		}
		if err := a.s.perms.Delete(g.ID); err != nil {
			a.s.log.Warn("permission on a deleted pool", "pool", pool, "err", err)
			continue
		}
		a.s.replicateToMembers(r, http.MethodDelete, "/api/v1/permissions/"+url.PathEscape(g.ID), nil)
	}
}

func (a *desktopsAPI) takeDesktop(w http.ResponseWriter, r *http.Request) {
	a.answer(w, a.svc.Release(r.PathValue("uuid"), ""))
}

func (a *desktopsAPI) answer(w http.ResponseWriter, err error) {
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// poolObject names a pool in permissions: short names are only unique per host.
func (a *desktopsAPI) poolObject(id string) perm.Object {
	host := "local"
	if a.s.cluster != nil {
		host = cmp.Or(a.s.cluster.SelfID(), host)
	}
	return perm.Object{Kind: perm.Desktops, ID: host + ":" + id}
}

// may tells whether somebody may have a desktop of a pool.
func (a *desktopsAPI) may(id auth.Identity, pool string) bool {
	return id.Token == "" && (id.Role >= auth.Admin || slices.Contains(a.s.relations(id, a.poolObject(pool)), perm.View))
}

// myDesktop is a pool as its users see it.
type myDesktop struct {
	Pool   string `json:"pool"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	HostID string `json:"hostId,omitempty"`
	Host   string `json:"host,omitempty"`
	// UUID and Running are of the desktop they have.
	UUID        string   `json:"uuid,omitempty"`
	Running     bool     `json:"running"`
	Addresses   []string `json:"addresses"`
	IdleMinutes int      `json:"idleMinutes"`
	// Full: every desktop is in use.
	Full bool `json:"full,omitempty"`
}

func (a *desktopsAPI) mine(ctx context.Context, id auth.Identity) []myDesktop {
	out := []myDesktop{}
	pools := a.svc.Pools()
	if len(pools) == 0 {
		return out
	}
	running := map[string]bool{}
	if ms, err := (desktopHost{a.s}).Machines(); err == nil {
		for _, m := range ms {
			running[strings.ToLower(m.UUID)] = m.Running
		}
	}
	var at map[string][]string
	for _, p := range pools {
		if !a.may(id, p.ID) {
			continue
		}
		x := myDesktop{Pool: p.ID, Name: p.Name, Kind: p.Kind, Addresses: []string{}, IdleMinutes: p.IdleMinutes, Full: len(p.Desktops) >= p.Max}
		for _, d := range p.Desktops {
			if d.User == "" && !d.Gone {
				x.Full = false
			}
			if d.User == id.Name && !d.Gone {
				if at == nil {
					at = a.addresses(ctx)
				}
				x.UUID, x.Running = d.UUID, running[d.UUID]
				x.Addresses = append(x.Addresses, at[d.UUID]...)
				x.Full = false
				break
			}
		}
		out = append(out, x)
	}
	return out
}

// addresses of the machines of this host: for a remote desktop program.
func (a *desktopsAPI) addresses(ctx context.Context) map[string][]string {
	out := map[string][]string{}
	g, ok := a.s.backend.(envVirt)
	if !ok {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ms, err := g.MachineAddresses(ctx)
	if err != nil {
		return out
	}
	for _, m := range ms {
		for _, n := range m.NICs {
			for _, ip := range n.Addresses {
				if !ip.IsLinkLocalUnicast() && !ip.IsLoopback() {
					out[strings.ToLower(m.UUID)] = append(out[strings.ToLower(m.UUID)], ip.String())
				}
			}
		}
	}
	return out
}

// myDesktops are the pools the caller may use, those of the other members too.
func (a *desktopsAPI) myDesktops(w http.ResponseWriter, r *http.Request) {
	id := identity(r)
	out := a.mine(r.Context(), id)
	if a.s.cluster != nil && a.s.cluster.Clustered() && id.Via == "" && r.URL.Query().Get("local") == "" {
		self := a.s.cluster.SelfID()
		nodes, _ := a.s.cluster.Members()
		parts := make([][]myDesktop, len(nodes))
		var wg sync.WaitGroup
		for i, n := range nodes {
			if n.ID == self {
				for j := range out {
					out[j].HostID, out[j].Host = n.ID, n.Name
				}
				continue
			}
			wg.Go(func() { parts[i] = a.ofMember(r.Context(), id, n) })
		}
		wg.Wait()
		for _, p := range parts {
			out = append(out, p...)
		}
	}
	slices.SortStableFunc(out, func(x, y myDesktop) int { return strings.Compare(x.Name, y.Name) })
	a.s.writeJSON(w, http.StatusOK, map[string]any{"desktops": out})
}

func (a *desktopsAPI) ofMember(ctx context.Context, id auth.Identity, n cluster.Node) []myDesktop {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var x struct{ Desktops []myDesktop }
	if err := a.s.callHost(ctx, id, n.ID, http.MethodGet, "/api/v1/desktops/mine?local=true", nil, &x); err != nil {
		return nil // it is down, and its desktops with it
	}
	for i := range x.Desktops {
		x.Desktops[i].HostID, x.Desktops[i].Host = n.ID, n.Name
	}
	return x.Desktops
}

// pool checks that the caller may use the pool in the path.
func (a *desktopsAPI) pool(w http.ResponseWriter, r *http.Request) (string, bool) {
	p := r.PathValue("pool")
	if !a.may(identity(r), p) {
		a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "you have no access to these desktops; ask an admin"})
		return "", false
	}
	return p, true
}

func (a *desktopsAPI) claimDesktop(w http.ResponseWriter, r *http.Request) {
	p, ok := a.pool(w, r)
	if !ok {
		return
	}
	d, err := a.svc.Claim(r.Context(), p, identity(r).Name)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, d.Name)
	a.s.writeJSON(w, http.StatusOK, map[string]string{"uuid": d.UUID, "name": d.Name})
}

// has is the caller's desktop of a pool.
func (a *desktopsAPI) has(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, ok := a.pool(w, r)
	if !ok {
		return "", false
	}
	for _, d := range a.svc.Of(identity(r).Name) {
		if d.Pool == p && d.UUID != "" {
			return d.UUID, true
		}
	}
	a.s.writeError(w, desktops.ErrNotFound)
	return "", false
}

func (a *desktopsAPI) restartDesktop(w http.ResponseWriter, r *http.Request) {
	if uuid, ok := a.has(w, r); ok {
		a.answer(w, desktopHost{a.s}.act(uuid, virt.ActionReset))
	}
}

func (a *desktopsAPI) returnDesktop(w http.ResponseWriter, r *http.Request) {
	if uuid, ok := a.has(w, r); ok {
		a.answer(w, a.svc.Release(uuid, identity(r).Name))
	}
}
