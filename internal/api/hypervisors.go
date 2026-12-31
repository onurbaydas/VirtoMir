package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
)

// Machines of other hypervisors: Incus, Cloud Hypervisor, Firecracker, crosvm, KubeVirt, Xen
// and bhyve (ADR-0084). QEMU/KVM machines and libvirt's LXC live under /api/v1/domains.
//
// Reading is for viewers, power, snapshots and consoles for operators, the rest for admins.
func (s *Server) hypervisorRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/hypervisors", s.listHypervisors)
	mux.HandleFunc("POST /api/v1/hypervisors/remotes", s.addRemoteHypervisor)
	mux.HandleFunc("DELETE /api/v1/hypervisors/remotes/{hv}", s.removeRemoteHypervisor)
	mux.HandleFunc("PUT /api/v1/hypervisors/kubeconfig", s.putKubeconfig)
	mux.HandleFunc("GET /api/v1/hypervisors/machines", s.listHypervisorMachines)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/options", s.hypervisorOptions)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/prepare", s.prepareHypervisor)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines", s.createHypervisorMachine)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/machines/{id}", s.getHypervisorMachine)
	mux.HandleFunc("DELETE /api/v1/hypervisors/{hv}/machines/{id}", s.deleteHypervisorMachine)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/actions/{action}", s.hypervisorAction)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/firewall", s.allowIn)
	mux.HandleFunc("DELETE /api/v1/hypervisors/{hv}/machines/{id}/firewall/{rule}", s.revokeIn)
	mux.HandleFunc("PUT /api/v1/hypervisors/{hv}/machines/{id}/address", s.fixAddress)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/snapshots", s.takeHypervisorSnapshot)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/snapshots/{name}/revert", s.revertHypervisorSnapshot)
	mux.HandleFunc("DELETE /api/v1/hypervisors/{hv}/machines/{id}/snapshots/{name}", s.deleteHypervisorSnapshot)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/machines/{id}/console", s.hypervisorConsole)
	s.platformRoutes(mux)
}

func (s *Server) hypervisorOf(w http.ResponseWriter, r *http.Request) (hypervisors.Hypervisor, bool) {
	h, err := s.hypervisors.Get(r.PathValue("hv"))
	if err != nil {
		s.writeError(w, err)
		return nil, false
	}
	return h, true
}

func (s *Server) listHypervisors(w http.ResponseWriter, r *http.Request) {
	if !seesAll(identity(r)) {
		s.writeJSON(w, http.StatusOK, map[string]any{"hypervisors": []hypervisors.Info{}})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"hypervisors": s.hypervisors.Infos(r.Context())})
}

func (s *Server) listHypervisorMachines(w http.ResponseWriter, r *http.Request) {
	ms, errs := s.hypervisors.Machines(r.Context())
	if !seesAll(identity(r)) {
		errs = map[string]string{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"machines": s.visibleMachines(identity(r), ms), "errors": errs})
}

func (s *Server) removeRemoteHypervisor(w http.ResponseWriter, r *http.Request) {
	hv := r.PathValue("hv")
	if err := s.hypervisors.RemoveRemote(hv); err != nil {
		s.writeError(w, err)
		return
	}
	s.forgetSchedules(hv)
	w.WriteHeader(http.StatusNoContent)
}

// forgetSchedules of the machines of a host that is gone.
func (s *Server) forgetSchedules(hv string) {
	if s.schedules != nil {
		for _, sc := range s.schedules.List("") {
			if strings.HasPrefix(sc.Domain, hv+":") {
				_ = s.schedules.Delete(sc.ID)
			}
		}
	}
}

func (s *Server) putKubeconfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kubeconfig string `json:"kubeconfig"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := s.hypervisors.SetKubeconfig(ctx, body.Kubeconfig)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, info)
}

func (s *Server) hypervisorOptions(w http.ResponseWriter, r *http.Request) {
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var o hypervisors.Options
	var err error
	if g, regional := h.(hypervisors.Regioner); regional {
		o, err = g.RegionOptions(ctx, r.URL.Query().Get("region"))
	} else {
		o, err = h.Options(ctx)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	for _, l := range []*[]hypervisors.Choice{&o.Types, &o.Images, &o.Kernels, &o.Networks, &o.Storages, &o.Groups} {
		if *l == nil {
			*l = []hypervisors.Choice{}
		}
	}
	s.writeJSON(w, http.StatusOK, o)
}

func (s *Server) prepareHypervisor(w http.ResponseWriter, r *http.Request) {
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	p, ok := h.(hypervisors.Preparer)
	if !ok {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "there is nothing to prepare for this hypervisor"})
		return
	}
	job := s.jobs.Start("hypervisor", "Prepare "+r.PathValue("hv"), func(ctx context.Context, report func(string)) (string, error) {
		return "", p.Prepare(ctx, report)
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) createHypervisorMachine(w http.ResponseWriter, r *http.Request) {
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	var spec hypervisors.Spec
	if !s.decode(w, r, &spec) {
		return
	}
	if !s.checkQuota(w, r, 1, max(1, spec.VCPUs), uint64(max(0, spec.MemoryMiB)), uint64(max(0, spec.DiskGiB))) {
		return
	}
	hv, who := r.PathValue("hv"), identity(r).Name
	job := s.jobs.Start("create", "Create machine "+spec.Name, func(ctx context.Context, report func(string)) (string, error) {
		id, err := h.Create(ctx, spec, report)
		if err == nil && id != "" {
			s.tagOwner(hypervisors.Key(hv, id), who)
		}
		return id, err
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) getHypervisorMachine(w http.ResponseWriter, r *http.Request) {
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	d, err := h.Machine(ctx, r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if identity(r).Role < auth.Admin {
		d.Definition = "" // cloud-init data and environments hold passwords
	}
	tag := s.hypervisors.Tag(machineKey(r))
	d.Project, d.Owner = tag.Project, tag.Owner
	if d.Can == nil {
		d.Can = []string{hypervisors.CanDelete}
		if _, ok := h.(imports.Foreign); ok && d.Type == "vm" {
			d.Can = append(d.Can, hypervisors.CanImport)
		}
	}
	s.writeJSON(w, http.StatusOK, d)
}

// hypervisorChange runs one change and answers 204.
func (s *Server) hypervisorChange(w http.ResponseWriter, r *http.Request, change func(context.Context, hypervisors.Hypervisor, string) error) {
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	// A clean shutdown or a restored snapshot takes its time.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if hypervisors.IsSlow(h) {
		s.slowChange(w, r, func(ctx context.Context) error { return change(ctx, h, r.PathValue("id")) })
		return
	}
	if err := change(ctx, h, r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// slowPatience is how long a request waits for a change in a cloud.
var slowPatience = 45 * time.Second

// slowChange runs a change that may take many minutes as a job. When it is through soon the
// answer is the usual one; otherwise it is 202 with the job, which goes on alone.
func (s *Server) slowChange(w http.ResponseWriter, r *http.Request, change func(context.Context) error) {
	done := make(chan error, 1)
	what := strings.TrimPrefix(r.URL.Path, "/api/v1/hypervisors/")
	if _, rest, ok := keyOfPath(r.URL.Path); ok {
		what = r.PathValue("hv") + ": " + strings.Join(append([]string{r.Method}, rest...), " ")
	}
	job := s.jobs.Start("cloud", what, func(ctx context.Context, report func(string)) (string, error) {
		report("Waiting for the cloud…")
		err := change(ctx)
		done <- err
		return "", err
	})
	select {
	case err := <-done:
		if err != nil {
			s.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case <-time.After(slowPatience):
		s.writeJSON(w, http.StatusAccepted, job)
	case <-r.Context().Done():
	}
}

// allowIn lets something through the firewall a cloud has in front of a machine.
func (s *Server) allowIn(w http.ResponseWriter, r *http.Request) {
	f, ok := platform[hypervisors.Firewaller](s, w, r, "firewall that can be changed from here")
	if !ok {
		return
	}
	var rule clouds.Rule
	if !s.decode(w, r, &rule) {
		return
	}
	s.slowChange(w, r, func(ctx context.Context) error { return f.Allow(ctx, r.PathValue("id"), rule) })
}

func (s *Server) revokeIn(w http.ResponseWriter, r *http.Request) {
	if f, ok := platform[hypervisors.Firewaller](s, w, r, "firewall that can be changed from here"); ok {
		s.slowChange(w, r, func(ctx context.Context) error { return f.Revoke(ctx, r.PathValue("id"), r.PathValue("rule")) })
	}
}

// fixAddress gives a machine a public address that stays, or gives it back.
func (s *Server) fixAddress(w http.ResponseWriter, r *http.Request) {
	f, ok := platform[hypervisors.Addresser](s, w, r, "public addresses to keep")
	if !ok {
		return
	}
	var b struct {
		Fixed bool `json:"fixed"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	s.slowChange(w, r, func(ctx context.Context) error { return f.FixAddress(ctx, r.PathValue("id"), b.Fixed) })
}

func (s *Server) deleteHypervisorMachine(w http.ResponseWriter, r *http.Request) {
	s.hypervisorChange(w, r, func(ctx context.Context, h hypervisors.Hypervisor, id string) error {
		if err := h.Delete(ctx, id); err != nil {
			return err
		}
		key := machineKey(r)
		s.hypervisors.Forget(key)
		if s.schedules != nil {
			s.schedules.DeleteForDomain(key)
		}
		return nil
	})
}

func (s *Server) hypervisorAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if !slices.Contains(hypervisors.Actions, action) {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "there is no action " + action})
		return
	}
	s.hypervisorChange(w, r, func(ctx context.Context, h hypervisors.Hypervisor, id string) error { return h.Action(ctx, id, action) })
}

func (s *Server) takeHypervisorSnapshot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	s.hypervisorChange(w, r, func(ctx context.Context, h hypervisors.Hypervisor, id string) error {
		return h.Snapshot(ctx, id, "take", body.Name)
	})
}

func (s *Server) revertHypervisorSnapshot(w http.ResponseWriter, r *http.Request) {
	s.hypervisorChange(w, r, func(ctx context.Context, h hypervisors.Hypervisor, id string) error {
		return hypervisors.Revert(ctx, h, id, r.PathValue("name"))
	})
}

func (s *Server) deleteHypervisorSnapshot(w http.ResponseWriter, r *http.Request) {
	s.hypervisorChange(w, r, func(ctx context.Context, h hypervisors.Hypervisor, id string) error {
		return h.Snapshot(ctx, id, "delete", r.PathValue("name"))
	})
}

func (s *Server) hypervisorConsole(w http.ResponseWriter, r *http.Request) {
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if identity(r).Role < auth.Admin {
		// A container's console is a root shell without a sign-in; a machine's asks who you are.
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		d, err := h.Machine(ctx, id)
		cancel()
		if err != nil {
			s.writeError(w, err)
			return
		}
		if d.Type == "container" {
			s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "a shell in a container is for administrators"})
			return
		}
	}
	s.serveTerminal(w, r, func(ctx context.Context) (engines.Terminal, error) { return h.Console(ctx, id) })
}
