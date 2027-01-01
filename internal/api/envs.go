package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/envs"
	"github.com/onurbaydas/virtomir/internal/jobs"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// envsAPI serves whole environments: copies of them, copies for branches, and changes tried on
// a copy first (internal/envs).
type envsAPI struct {
	s      *Server
	store  *envs.Store
	engine *envs.Engine
	spaces *envs.Netns
}

// envVirt is what copying needs beyond Backend (implemented by *virt.Client).
type envVirt interface {
	MachineAddresses(ctx context.Context) ([]virt.MachineAddresses, error)
	GroupNICs(uuid string) ([]virt.GroupNIC, error)
	CopyGroup(ctx context.Context, spec virt.GroupSpec, report func(string)) ([]virt.GroupCopy, time.Time, error)
	CreateSegment(name, bridge string) error
	GuestExecIn(ctx context.Context, uuid string, argv []string, in []byte) (out, errout []byte, code int, err error)
}

// newEnvsAPI opens the environments of the state folder. An error says that a broken file was
// set aside; the API works all the same.
func newEnvsAPI(s *Server, dir string) (*envsAPI, error) {
	st, err := envs.OpenStore(dir, s.log)
	if st == nil {
		return nil, err
	}
	a := &envsAPI{s: s, store: st, spaces: &envs.Netns{Dir: filepath.Join(dir, "envs"), Run: envs.Exec{}, Log: s.log}}
	a.engine = envs.New(st, envHost{s}, a.spaces, s.log)
	a.engine.OnReady = s.live.Refresh
	return a, err
}

// Run keeps the copies until ctx ends; at most one per process.
func (a *envsAPI) Run(ctx context.Context) {
	defer a.spaces.Close()
	a.engine.Run(ctx, func(title string, w envs.Work) { a.start("environment", title, w) })
}

func (a *envsAPI) start(kind, title string, w envs.Work) jobs.Job {
	return a.s.jobs.Start(kind, title, func(ctx context.Context, report func(string)) (string, error) {
		defer a.s.live.Refresh()
		return "", w(ctx, report)
	})
}

// routes: reading is for viewers. Operators copy the environments that allow it and look after
// their own copies; everything else is for admins. The webhooks check a signature instead.
func (a *envsAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/envs", a.listEnvs)
	mux.HandleFunc("POST /api/v1/envs", a.saveEnv)
	mux.HandleFunc("PUT /api/v1/envs/{id}", a.saveEnv)
	mux.HandleFunc("DELETE /api/v1/envs/{id}", a.deleteEnv)
	mux.HandleFunc("POST /api/v1/envs/{id}/secret", a.newEnvSecret)
	mux.HandleFunc("POST /api/v1/envs/{id}/copies", a.copyEnv)
	mux.HandleFunc("GET /api/v1/env-copies/{id}", a.getEnvCopy)
	mux.HandleFunc("DELETE /api/v1/env-copies/{id}", a.deleteEnvCopy)
	mux.HandleFunc("POST /api/v1/env-copies/{id}/extend", a.extendEnvCopy)
	mux.HandleFunc("POST /api/v1/env-copies/{id}/cancel", a.cancelEnvCopy)
	mux.HandleFunc("POST /api/v1/env-copies/{id}/forwards", a.addEnvForward)
	mux.HandleFunc("DELETE /api/v1/env-copies/{id}/forwards/{port}", a.deleteEnvForward)
	mux.HandleFunc("POST /api/v1/env-trials", a.startEnvTrial)
	mux.HandleFunc("GET /api/v1/env-trials/{id}", a.getEnvTrial)
	mux.HandleFunc("DELETE /api/v1/env-trials/{id}", a.deleteEnvTrial)
	mux.HandleFunc("POST /api/v1/env-trials/{id}/apply", a.applyEnvTrial)
	mux.HandleFunc("POST /api/v1/env-trials/{id}/revert", a.revertEnvTrial)
	mux.HandleFunc("POST /api/v1/env-hooks/{id}", a.envHook)
}

func (a *envsAPI) fail(w http.ResponseWriter, err error) {
	for e, status := range map[error]int{envs.ErrNotFound: http.StatusNotFound, envs.ErrInvalid: http.StatusUnprocessableEntity, envs.ErrRefused: http.StatusConflict, envs.ErrSignature: http.StatusUnauthorized} {
		if errors.Is(err, e) {
			a.s.writeJSON(w, status, map[string]string{"error": strings.TrimPrefix(err.Error(), e.Error()+": ")})
			return
		}
	}
	a.s.writeError(w, err)
}

func (a *envsAPI) listEnvs(w http.ResponseWriter, r *http.Request) {
	es, cs, ts := a.store.Environments(), a.store.Copies(), a.store.Trials()
	if identity(r).Role < auth.Admin { // scripts may hold what others must not read
		for i := range es {
			if es[i].Hook != nil {
				es[i].Hook.Script = ""
			}
			for _, m := range es[i].Members {
				hideScripts(m.Checks)
			}
		}
		for i := range cs {
			cs[i] = publicCopy(cs[i])
		}
		for i := range ts {
			ts[i] = publicTrial(ts[i])
		}
	}
	hooks := map[string]bool{}
	for _, e := range es {
		hooks[e.ID] = a.store.Secret(e.ID) != ""
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"environments": es, "copies": cs, "trials": ts, "secrets": hooks})
}

// The store hands out copies of its own, so these change nothing that is kept.
func hideScripts(cs []envs.Check) {
	for i := range cs {
		cs[i].Script = ""
	}
}

func publicCopy(c envs.Copy) envs.Copy {
	for _, m := range c.Machines {
		hideScripts(m.Checks)
	}
	return c
}

func publicTrial(t envs.Trial) envs.Trial {
	t.Change.Script = ""
	hideScripts(t.Checks)
	for _, o := range []*envs.Outcome{t.Tried, t.Real} {
		if o != nil {
			o.Output = ""
		}
	}
	return t
}

func (a *envsAPI) saveEnv(w http.ResponseWriter, r *http.Request) {
	var e envs.Environment
	if !a.s.decode(w, r, &e) {
		return
	}
	e.ID = r.PathValue("id")
	noteDetail(r, e.Name)
	e, err := a.store.SaveEnvironment(e, identity(r).Name)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, e)
}

func (a *envsAPI) deleteEnv(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteEnvironment(r.PathValue("id")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *envsAPI) newEnvSecret(w http.ResponseWriter, r *http.Request) {
	secret, err := a.store.NewSecret(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]string{"secret": secret, "path": "/api/v1/env-hooks/" + r.PathValue("id")})
}

func (a *envsAPI) copyEnv(w http.ResponseWriter, r *http.Request) {
	var q envs.Request
	if !a.s.decode(w, r, &q) {
		return
	}
	id := identity(r)
	q.Environment, q.Owner, q.Admin = r.PathValue("id"), id.Name, id.Role == auth.Admin
	c, work, err := a.engine.Create(r.Context(), q)
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, c.Name)
	a.s.writeJSON(w, http.StatusAccepted, map[string]any{"copy": c, "job": a.start("environment", "Copy "+c.EnvName+" to "+c.Name, work)})
}

func (a *envsAPI) getEnvCopy(w http.ResponseWriter, r *http.Request) {
	c, err := a.store.Copy(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	if identity(r).Role < auth.Admin {
		c = publicCopy(c)
	}
	a.s.writeJSON(w, http.StatusOK, c)
}

// ownCopy is the copy of a request that its owner or an admin makes.
func (a *envsAPI) ownCopy(w http.ResponseWriter, r *http.Request) (envs.Copy, bool) {
	c, err := a.store.Copy(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return c, false
	}
	if id := identity(r); id.Role != auth.Admin && c.Owner != id.Name {
		a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "this copy belongs to " + c.Owner})
		return c, false
	}
	noteDetail(r, c.Name)
	return c, true
}

func (a *envsAPI) deleteEnvCopy(w http.ResponseWriter, r *http.Request) {
	c, ok := a.ownCopy(w, r)
	if !ok {
		return
	}
	c, work, err := a.engine.Delete(c.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusAccepted, a.start("environment", "Delete "+c.Name, work))
}

func (a *envsAPI) extendEnvCopy(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Hours int `json:"hours"`
	}
	c, ok := a.ownCopy(w, r)
	if !ok || !a.s.decode(w, r, &b) {
		return
	}
	a.answer(w)(a.engine.Extend(c.ID, b.Hours))
}

func (a *envsAPI) answer(w http.ResponseWriter) func(envs.Copy, error) {
	return func(c envs.Copy, err error) {
		if err != nil {
			a.fail(w, err)
			return
		}
		a.s.writeJSON(w, http.StatusOK, c)
	}
}

func (a *envsAPI) cancelEnvCopy(w http.ResponseWriter, r *http.Request) {
	c, ok := a.ownCopy(w, r)
	if !ok {
		return
	}
	if err := a.engine.Cancel(c.ID); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (a *envsAPI) addEnvForward(w http.ResponseWriter, r *http.Request) {
	var f envs.ForwardRequest
	c, ok := a.ownCopy(w, r)
	if !ok || !a.s.decode(w, r, &f) {
		return
	}
	a.answer(w)(a.engine.AddForward(c.ID, f))
}

func (a *envsAPI) deleteEnvForward(w http.ResponseWriter, r *http.Request) {
	c, ok := a.ownCopy(w, r)
	if !ok {
		return
	}
	port, _ := strconv.Atoi(r.PathValue("port"))
	a.answer(w)(a.engine.RemoveForward(c.ID, port))
}

func (a *envsAPI) startEnvTrial(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Machine     string       `json:"machine"`
		Environment string       `json:"environment"`
		Change      envs.Change  `json:"change"`
		Checks      []envs.Check `json:"checks"`
		Hours       int          `json:"hours"`
		Linked      bool         `json:"linked"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	inside := b.Change.Kind != "size"
	for _, c := range b.Checks {
		inside = inside || c.Kind == "script"
	}
	if inside && !a.s.guestAllowed(w) {
		return
	}
	t, work, err := a.engine.StartTrial(r.Context(), envs.Trial{Machine: b.Machine, Environment: b.Environment, Change: b.Change, Checks: b.Checks, Hours: b.Hours, Linked: b.Linked, Owner: identity(r).Name})
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, t.MachineName+": "+t.Change.Kind)
	a.s.writeJSON(w, http.StatusAccepted, map[string]any{"trial": t, "job": a.start("trial", "Try a change on a copy of "+t.MachineName, work)})
}

func (a *envsAPI) getEnvTrial(w http.ResponseWriter, r *http.Request) {
	t, err := a.store.Trial(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	if identity(r).Role < auth.Admin {
		t = publicTrial(t)
	}
	a.s.writeJSON(w, http.StatusOK, t)
}

func (a *envsAPI) deleteEnvTrial(w http.ResponseWriter, r *http.Request) {
	if err := a.engine.DeleteTrial(r.PathValue("id")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *envsAPI) applyEnvTrial(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AutoRevert bool `json:"autoRevert"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	t, work, err := a.engine.ApplyTrial(r.PathValue("id"), identity(r).Name, b.AutoRevert)
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, t.MachineName+": "+t.Change.Kind)
	a.s.writeJSON(w, http.StatusAccepted, map[string]any{"trial": t, "job": a.start("trial", "Make the tried change on "+t.MachineName, work)})
}

func (a *envsAPI) revertEnvTrial(w http.ResponseWriter, r *http.Request) {
	t, err := a.engine.RevertTrial(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, t.MachineName)
	a.s.done(w, http.StatusOK, t)
}

// envHook is called by GitHub or GitLab. Nobody is signed in: the signature decides, and an
// unknown environment answers like a wrong signature.
func (a *envsAPI) envHook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 5<<20))
	if err != nil {
		a.s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "the call is too large"})
		return
	}
	env, err := a.store.Environment(r.PathValue("id"))
	if err != nil || env.Hook == nil || !env.Hook.Enabled {
		a.fail(w, envs.ErrSignature)
		return
	}
	p, ok, err := envs.ParseHook(env.Hook.Provider, a.store.Secret(env.ID), r.Header, body)
	if err != nil {
		a.fail(w, err)
		return
	}
	if !ok {
		a.s.writeJSON(w, http.StatusOK, map[string]string{"result": "nothing to do for this event"})
		return
	}
	if p.Delivery != "" && !a.store.FirstDelivery(env.ID+" "+p.Delivery) {
		a.s.writeJSON(w, http.StatusOK, map[string]string{"result": "this call was handled already"})
		return
	}
	noteDetail(r, env.Name+": "+p.Branch)
	c, work, say, err := a.engine.HandlePush(r.Context(), env, p)
	if err != nil {
		a.fail(w, err)
		return
	}
	res := map[string]any{"result": say}
	if c.ID != "" {
		res["copy"] = c.ID
	}
	if work != nil {
		res["job"] = a.start("environment", env.Name+": "+p.Branch, work).ID
	}
	a.s.writeJSON(w, http.StatusAccepted, res)
}

// envHost gives internal/envs this host's libvirt.
type envHost struct{ s *Server }

var errNoEnvs = &httpError{http.StatusNotImplemented, "copying environments is not available on this host"}

func (h envHost) virt() (envVirt, error) {
	v, ok := h.s.backend.(envVirt)
	if !ok {
		return nil, errNoEnvs
	}
	return v, nil
}

func (h envHost) Domains() ([]virt.Domain, error)    { return h.s.backend.ListDomains() }
func (h envHost) Networks() ([]virt.VNetwork, error) { return h.s.backend.ListNetworks() }

func (h envHost) Addresses(ctx context.Context) ([]virt.MachineAddresses, error) {
	v, err := h.virt()
	if err != nil {
		return nil, err
	}
	return v.MachineAddresses(ctx)
}

func (h envHost) NICs(uuid string) ([]virt.GroupNIC, error) {
	v, err := h.virt()
	if err != nil {
		return nil, err
	}
	return v.GroupNICs(uuid)
}

func (h envHost) CopyGroup(ctx context.Context, spec virt.GroupSpec, report func(string)) ([]virt.GroupCopy, time.Time, error) {
	v, err := h.virt()
	if err != nil {
		return nil, time.Time{}, err
	}
	return v.CopyGroup(ctx, spec, report)
}

func (h envHost) CreateSegment(name, bridge string) error {
	v, err := h.virt()
	if err != nil {
		return err
	}
	return v.CreateSegment(name, bridge)
}

func (h envHost) DeleteNetwork(name string) error         { return h.s.backend.DeleteNetwork(name) }
func (h envHost) Action(uuid string, a virt.Action) error { return h.s.backend.DomainAction(uuid, a) }
func (h envHost) FreeMemoryMiB() (uint64, error) {
	free := virt.MemAvailableKiB() >> 10
	if free == 0 {
		return 0, errors.New("this host does not tell how much memory is free")
	}
	return free, nil
}

func (h envHost) Delete(uuid string) error {
	if _, err := h.s.backend.Delete(uuid, true); err != nil {
		return err
	}
	if f, ok := h.s.backend.(Firewaller); ok {
		if err := f.RemoveFirewall(uuid); err != nil {
			h.s.log.Warn("firewall of deleted machine", "machine", uuid, "err", err)
		}
	}
	return nil
}

func (h envHost) Exec(ctx context.Context, uuid string, argv []string, in string) (envs.Output, error) {
	if h.s.guestExecOff {
		return envs.Output{}, errors.New("running programs in machines is turned off on this host (-guest-exec=false)")
	}
	v, err := h.virt()
	if err != nil {
		return envs.Output{}, err
	}
	out, errout, code, err := v.GuestExecIn(ctx, uuid, argv, []byte(in))
	return envs.Output{Code: code, Stdout: string(out), Stderr: string(errout)}, err
}

func (h envHost) Snapshot(uuid, name, description string) (string, error) {
	return h.s.backend.CreateSnapshot(uuid, virt.SnapshotSpec{Name: name, Description: description})
}

func (h envHost) Revert(uuid, snapshot string) error {
	_, err := h.s.backend.RevertSnapshot(uuid, snapshot, true)
	return err
}

func (h envHost) SetSize(uuid string, vcpus int, memoryMiB uint64) error {
	v, err := h.s.backend.GetSettings(uuid)
	if err != nil {
		return err
	}
	set := v.Settings
	set.VCPUs, set.MaxVCPUs = uint(vcpus), uint(vcpus)
	set.MemoryMiB, set.CurrentMemoryMiB = memoryMiB, memoryMiB
	if set.Sockets*set.Cores*set.Threads != 0 {
		set.Sockets, set.Cores, set.Threads = 1, vcpus, 1
	}
	_, err = h.s.backend.SaveSettings(uuid, set)
	return err
}
