package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/gpuwork"
	"github.com/onurbaydas/virtomir/internal/hostinfo"
)

// Work for the GPUs a host keeps for itself (internal/gpuwork): a server for language models,
// which programs reach through VirtoMir with its tokens, and a queue of jobs. Both are of one
// host; a job may be given to whichever member has a card for it.

type gpuWorkAPI struct {
	s   *Server
	svc *gpuwork.Service
}

func newGPUWorkAPI(s *Server, dir string) *gpuWorkAPI {
	svc, err := gpuwork.Open(dir, s.engines, s.log)
	if err != nil {
		s.log.Warn("GPU work: what was kept could not be read", "err", err)
	}
	svc.GPUs, svc.Size = s.gpusWithMachines, s.hostSize
	return &gpuWorkAPI{s, svc}
}

// gpusWithMachines are this host's GPUs with the machines that have them.
func (s *Server) gpusWithMachines(ctx context.Context) []hostinfo.GPU {
	return s.hardwareOnly(ctx).GPUs
}

// RunGPUWork keeps the model server up and the queue moving.
func (s *Server) RunGPUWork(ctx context.Context) {
	s.gpuWork.svc.Resume()
	s.gpuWork.svc.Run(ctx)
}

func (a *gpuWorkAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/models", a.getModels)
	mux.HandleFunc("PUT /api/v1/models/settings", a.setModels)
	mux.HandleFunc("POST /api/v1/models/update", a.updateModelServer)
	mux.HandleFunc("POST /api/v1/models/fetch", a.fetchModel)
	mux.HandleFunc("DELETE /api/v1/models/items/{name...}", a.removeModel)
	// What programs for OpenAI's API call: its address is https://…/api/v1/models/v1.
	mux.HandleFunc("GET /api/v1/models/v1/models", a.openAIModels)
	mux.HandleFunc("POST /api/v1/models/v1/{call...}", a.askModel)

	mux.HandleFunc("GET /api/v1/gpu/jobs", a.listGPUJobs)
	mux.HandleFunc("POST /api/v1/gpu/jobs", a.addGPUJob)
	mux.HandleFunc("DELETE /api/v1/gpu/jobs/{id}", a.stopGPUJob)
	mux.HandleFunc("GET /api/v1/gpu/jobs/{id}/logs", a.gpuJobLogs)
}

func (a *gpuWorkAPI) getModels(w http.ResponseWriter, r *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.svc.Models(r.Context()))
}

// modelWish is what an admin sets; which engine and port is VirtoMir's business.
type modelWish struct {
	On          bool     `json:"on"`
	Cards       []string `json:"cards"`
	KeepMinutes int      `json:"keepMinutes"`
	Yield       bool     `json:"yield"`
}

func (m modelWish) settings() gpuwork.ModelSettings {
	return gpuwork.ModelSettings{On: m.On, Cards: m.Cards, KeepMinutes: m.KeepMinutes, Yield: m.Yield}
}

// setModels answers with a job: switching on downloads the server first.
func (a *gpuWorkAPI) setModels(w http.ResponseWriter, r *http.Request) {
	var b modelWish
	if !a.s.decode(w, r, &b) {
		return
	}
	title := "Switch the model server off"
	if b.On {
		title = "Set up the model server"
	}
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("models", title, func(ctx context.Context, report func(string)) (string, error) {
		if b.On {
			report("Downloading the model server…")
			if err := a.svc.FetchServer(ctx, b.Cards, false, report); err != nil {
				return "", err
			}
		}
		if err := a.svc.SetModels(ctx, b.settings()); err != nil {
			return "", err
		}
		if !b.On {
			return "", nil
		}
		report("Starting the model server…")
		return "", a.up(ctx)
	}))
}

// up waits until the server answers.
func (a *gpuWorkAPI) up(ctx context.Context) error {
	for range 60 {
		switch st := a.svc.Models(ctx); st.State {
		case "running", "stepped-aside":
			return nil
		case "failed":
			return errors.New(st.Problem)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
			a.svc.Look(ctx)
		}
	}
	return errors.New("the model server does not answer after a minute; its container is called virtomir-models")
}

func (a *gpuWorkAPI) updateModelServer(w http.ResponseWriter, _ *http.Request) {
	set := a.svc.ModelSettings()
	if !set.On {
		a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": "the model server of this host is switched off"})
		return
	}
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("models", "Update the model server", func(ctx context.Context, report func(string)) (string, error) {
		if err := a.svc.FetchServer(ctx, set.Cards, true, report); err != nil {
			return "", err
		}
		a.svc.Look(ctx)
		return "", a.up(ctx)
	}))
}

func (a *gpuWorkAPI) fetchModel(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	b.Name = strings.TrimSpace(b.Name)
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("models", "Download "+b.Name, func(ctx context.Context, report func(string)) (string, error) {
		return b.Name, a.svc.FetchModel(ctx, b.Name, report)
	}))
}

func (a *gpuWorkAPI) removeModel(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.RemoveModel(r.Context(), r.PathValue("name")); err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// openAIModels lists the models the way OpenAI's API does, without asking the server twice.
func (a *gpuWorkAPI) openAIModels(w http.ResponseWriter, r *http.Request) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	out := []model{}
	for _, m := range a.svc.Models(r.Context()).Models {
		out = append(out, model{m.Name, "model", m.Modified.Unix(), "virtomir"})
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

// maxAsk is the largest question: pictures are sent inside it.
const maxAsk = 64 << 20

func (a *gpuWorkAPI) askModel(w http.ResponseWriter, r *http.Request) {
	call := r.PathValue("call")
	if !slices.Contains(gpuwork.Asks, call) {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "the model server answers " + strings.Join(gpuwork.Asks, ", ")})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAsk)
	if err := a.svc.Proxy(w, r, call); err != nil {
		a.s.writeError(w, err)
	}
}

// gpuJobs is the queue of a host.
type gpuJobs struct {
	Jobs  []gpuwork.Job  `json:"jobs"`
	Cards []gpuwork.Card `json:"cards"`
}

func mayStop(id auth.Identity, j gpuwork.Job) bool { return id.Role >= auth.Admin || j.By == id.Name }

func (a *gpuWorkAPI) listGPUJobs(w http.ResponseWriter, r *http.Request) {
	x := gpuJobs{a.svc.Jobs(), a.svc.Cards(r.Context())}
	for i, j := range x.Jobs { // people put their keys there
		if !mayStop(identity(r), j) {
			x.Jobs[i].Env = []string{}
			for _, e := range j.Env {
				k, _, _ := strings.Cut(e, "=")
				x.Jobs[i].Env = append(x.Jobs[i].Env, k+"=••••••••")
			}
		}
	}
	a.s.writeJSON(w, http.StatusOK, x)
}

// gpuJobWish is a new job.
type gpuJobWish struct {
	Name       string   `json:"name"`
	Image      string   `json:"image"`
	Command    []string `json:"command"`
	Env        []string `json:"env"`
	GPUs       int      `json:"gpus"`
	MinCardMiB int64    `json:"minCardMiB"`
	MemoryMiB  int64    `json:"memoryMiB"`
	CPUs       float64  `json:"cpus"`
	Folder     string   `json:"folder"`
	MaxMinutes int      `json:"maxMinutes"`
	Urgent     bool     `json:"urgent"`
}

func (j gpuJobWish) job() gpuwork.Job {
	return gpuwork.Job{Name: j.Name, Image: j.Image, Command: j.Command, Env: j.Env, GPUs: j.GPUs, MinCardMiB: j.MinCardMiB,
		MemoryMiB: j.MemoryMiB, CPUs: j.CPUs, Folder: j.Folder, MaxMinutes: j.MaxMinutes, Urgent: j.Urgent}
}

type gpuJobPlaced struct {
	gpuwork.Job
	HostID string `json:"hostId,omitempty"`
}

// addGPUJob puts a job in this host's queue; with ?anywhere=true in that of the member that can
// start it first.
func (a *gpuWorkAPI) addGPUJob(w http.ResponseWriter, r *http.Request) {
	var b gpuJobWish
	if !a.s.decode(w, r, &b) {
		return
	}
	id := identity(r)
	if b.Urgent && id.Role < auth.Admin {
		a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "only admins put a job before the others"})
		return
	}
	if r.URL.Query().Get("anywhere") == "true" && a.s.cluster != nil && a.s.cluster.Clustered() {
		if host := a.bestHost(r.Context(), id, b); host != "" && host != a.s.cluster.SelfID() {
			var j gpuwork.Job
			if err := a.s.callHost(r.Context(), id, host, http.MethodPost, "/api/v1/gpu/jobs", b, &j); err != nil {
				a.s.writeError(w, err)
				return
			}
			a.s.writeJSON(w, http.StatusCreated, gpuJobPlaced{j, host})
			return
		}
	}
	j, err := a.svc.Add(r.Context(), b.job(), id.Name)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, j.Name+": "+j.Image)
	a.s.writeJSON(w, http.StatusCreated, gpuJobPlaced{Job: j})
}

// bestHost is the member with enough free cards and the shortest queue; "" when none suits.
func (a *gpuWorkAPI) bestHost(ctx context.Context, id auth.Identity, b gpuJobWish) string {
	nodes, _ := a.s.cluster.Members()
	all := make([]*gpuJobs, len(nodes))
	done := make(chan struct{})
	for i, n := range nodes {
		go func() {
			defer func() { done <- struct{}{} }()
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var x gpuJobs
			if a.s.callHost(c, id, n.ID, http.MethodGet, "/api/v1/gpu/jobs", nil, &x) == nil {
				all[i] = &x
			}
		}()
	}
	for range nodes {
		<-done
	}
	best, score := "", 0
	for i, x := range all {
		if x == nil {
			continue
		}
		if v, ok := hostScore(*x, max(1, b.GPUs), b.MinCardMiB); ok && (best == "" || v > score) {
			best, score = nodes[i].ID, v
		}
	}
	return best
}

// hostScore: a host that can start the job now beats every other; then the shorter queue wins.
func hostScore(x gpuJobs, gpus int, minMiB int64) (score int, ok bool) {
	suits, free, open := 0, 0, 0
	for _, c := range x.Cards {
		if !c.Usable || c.MemTotalMiB < float64(minMiB) {
			continue
		}
		suits++
		if c.Job == "" && !c.Models {
			free++
		}
	}
	for _, j := range x.Jobs {
		if j.Finished.IsZero() {
			open++
		}
	}
	waiting := slices.ContainsFunc(x.Jobs, func(j gpuwork.Job) bool { return j.State == gpuwork.Waiting })
	score = -open
	if free >= gpus && !waiting {
		score += 1_000_000 + free
	}
	return score, suits >= gpus
}

func (a *gpuWorkAPI) stopGPUJob(w http.ResponseWriter, r *http.Request) {
	j, err := a.svc.Job(r.PathValue("id"))
	if err == nil && !mayStop(identity(r), j) {
		a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "only " + cmp.Or(j.By, "its owner") + " or an admin may do that"})
		return
	}
	if err == nil {
		noteDetail(r, j.Name)
		err = a.svc.Stop(r.Context(), j.ID)
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *gpuWorkAPI) gpuJobLogs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	o := engines.LogOptions{Tail: 1000}
	if n, err := strconv.Atoi(r.URL.Query().Get("tail")); err == nil && n > 0 {
		o.Tail = min(n, 10000)
	}
	out := &textStream{w: w}
	if err := a.svc.Logs(ctx, r.PathValue("id"), o, out); err != nil && !out.begun {
		a.s.writeError(w, err)
		return
	}
	out.begin()
}

// modelsPath: a question to the model server, which is no change to anything.
func modelsPath(path string) bool {
	p, err := url.PathUnescape(path)
	return err == nil && strings.HasPrefix(p, "/api/v1/models/v1/") && !strings.Contains(p, "..")
}
