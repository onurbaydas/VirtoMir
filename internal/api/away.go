package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/onurbaydas/virtomir/internal/away"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

// Containers elsewhere (internal/away): engines over TLS, Kubernetes clusters, services of
// clouds and registries. Admins only: a cluster's sign-in usually may do everything there. An
// engine itself is used through /api/v1/engines and /api/v1/containers with ?server=<its id>.

type awayAPI struct {
	s   *Server
	svc *away.Service
}

// noAccounts stands in where cloud accounts are not available.
type noAccounts struct{}

func (noAccounts) List() []imports.Cloud            { return nil }
func (noAccounts) Get(string) (imports.Cloud, bool) { return imports.Cloud{}, false }

func newAwayAPI(s *Server, path string) *awayAPI {
	var accounts away.Accounts = noAccounts{}
	if s.clouds != nil {
		accounts = s.clouds
	}
	svc, err := away.Open(path, accounts)
	if err != nil {
		s.log.Warn("containers elsewhere: what was kept could not be read", "err", err)
	}
	return &awayAPI{s: s, svc: svc}
}

// RegistryLogin is the saved sign-in to an image registry.
func (s *Server) RegistryLogin(registry string) (user, secret string) {
	return s.away.svc.Login(context.Background(), registry)
}

func (a *awayAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/away", a.awayState)
	mux.HandleFunc("PUT /api/v1/away/places", a.putPlace)
	mux.HandleFunc("DELETE /api/v1/away/places/{id}", a.deletePlace)
	mux.HandleFunc("PUT /api/v1/away/registries", a.putRegistry)
	mux.HandleFunc("DELETE /api/v1/away/registries/{host}", a.deleteRegistry)
	mux.HandleFunc("GET /api/v1/away/clusters", a.cloudClusters)
	mux.HandleFunc("GET /api/v1/away/clusters/{id}", a.clusterOverview)
	mux.HandleFunc("GET /api/v1/away/clusters/{id}/things", a.clusterThings)
	mux.HandleFunc("POST /api/v1/away/clusters/{id}/deploy", a.deployToCluster)
	mux.HandleFunc("POST /api/v1/away/clusters/{id}/apply", a.applyToCluster)
	mux.HandleFunc("PUT /api/v1/away/clusters/{id}/{ns}/{kind}/{name}", a.changeWorkload)
	mux.HandleFunc("DELETE /api/v1/away/clusters/{id}/{ns}/{kind}/{name}", a.removeObject)
	mux.HandleFunc("GET /api/v1/away/clusters/{id}/{ns}/pods/{name}/logs", a.podLogs)
	mux.HandleFunc("GET /api/v1/away/clusters/{id}/{ns}/pods/{name}/shell", a.podShell)
	mux.HandleFunc("GET /api/v1/away/services", a.cloudApps)
	mux.HandleFunc("POST /api/v1/away/services", a.createCloudApp)
	mux.HandleFunc("PUT /api/v1/away/services/{id}", a.changeCloudApp)
	mux.HandleFunc("DELETE /api/v1/away/services/{id}", a.deleteCloudApp)
}

func (a *awayAPI) ok(w http.ResponseWriter, err error) {
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *awayAPI) awayState(w http.ResponseWriter, r *http.Request) {
	a.s.writeJSON(w, http.StatusOK, map[string]any{"places": a.svc.Places(), "registries": a.svc.Registries()})
}

func (a *awayAPI) putPlace(w http.ResponseWriter, r *http.Request) {
	var p away.Place
	if !a.s.decode(w, r, &p) {
		return
	}
	noteDetail(r, p.Name)
	info, err := a.svc.Put(r.Context(), p)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, info)
}

func (a *awayAPI) deletePlace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	noteDetail(r, a.svc.Name(id))
	a.ok(w, a.svc.Delete(id))
}

func (a *awayAPI) putRegistry(w http.ResponseWriter, r *http.Request) {
	var x away.Registry
	if !a.s.decode(w, r, &x) {
		return
	}
	noteDetail(r, x.Host)
	a.ok(w, a.svc.PutRegistry(r.Context(), x))
}

func (a *awayAPI) deleteRegistry(w http.ResponseWriter, r *http.Request) {
	a.ok(w, a.svc.DeleteRegistry(r.PathValue("host")))
}

func (a *awayAPI) cloudClusters(w http.ResponseWriter, r *http.Request) {
	list, errs := a.svc.Clusters(r.Context(), r.URL.Query().Get("fresh") == "true")
	a.s.writeJSON(w, http.StatusOK, map[string]any{"clusters": list, "errors": errs})
}

func (a *awayAPI) clusterOverview(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	o, err := a.svc.Overview(ctx, r.PathValue("id"))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, o)
}

func (a *awayAPI) clusterThings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	t, err := a.svc.Things(ctx, r.PathValue("id"), r.URL.Query().Get("namespace"))
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, t)
}

func (a *awayAPI) deployToCluster(w http.ResponseWriter, r *http.Request) {
	var d away.Deploy
	if !a.s.decode(w, r, &d) {
		return
	}
	noteDetail(r, fmt.Sprintf("%s (%s) on %s", d.Name, d.Image, a.svc.Name(r.PathValue("id"))))
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	a.ok(w, a.svc.Deploy(ctx, r.PathValue("id"), d))
}

func (a *awayAPI) applyToCluster(w http.ResponseWriter, r *http.Request) {
	var in struct {
		YAML      string `json:"yaml"`
		Namespace string `json:"namespace"`
		Try       bool   `json:"try"`
	}
	if !a.s.decode(w, r, &in) {
		return
	}
	noteDetail(r, "on "+a.svc.Name(r.PathValue("id")))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	done, err := a.svc.ApplyYAML(ctx, r.PathValue("id"), in.YAML, in.Namespace, in.Try)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"objects": done})
}

func (a *awayAPI) object(r *http.Request) string {
	return r.PathValue("ns") + "/" + r.PathValue("name") + " on " + a.svc.Name(r.PathValue("id"))
}

func (a *awayAPI) changeWorkload(w http.ResponseWriter, r *http.Request) {
	var c away.Change
	if !a.s.decode(w, r, &c) {
		return
	}
	noteDetail(r, a.object(r))
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	a.ok(w, a.svc.Change(ctx, r.PathValue("id"), r.PathValue("ns"), r.PathValue("kind"), r.PathValue("name"), c))
}

func (a *awayAPI) removeObject(w http.ResponseWriter, r *http.Request) {
	noteDetail(r, a.object(r))
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	a.ok(w, a.svc.Remove(ctx, r.PathValue("id"), r.PathValue("ns"), r.PathValue("kind"), r.PathValue("name")))
}

// logs: ?container=&tail=500&follow=true&timestamps=true as plain text.
func (a *awayAPI) podLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	o := engines.LogOptions{Tail: 500, Follow: q.Get("follow") == "true", Timestamps: q.Get("timestamps") == "true"}
	if n, err := strconv.Atoi(q.Get("tail")); err == nil && n > 0 {
		o.Tail = min(n, 10000)
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if o.Follow {
		go a.s.watchSession(ctx, cancel, r)
	}
	out := &textStream{w: w}
	if err := a.svc.Logs(ctx, r.PathValue("id"), r.PathValue("ns"), r.PathValue("name"), q.Get("container"), o, out); err != nil && !out.begun {
		a.s.writeError(w, err)
		return
	}
	out.begin()
}

func (a *awayAPI) podShell(w http.ResponseWriter, r *http.Request) {
	noteDetail(r, a.object(r))
	a.s.serveTerminal(w, r, func(ctx context.Context) (engines.Terminal, error) {
		return a.svc.Shell(ctx, r.PathValue("id"), r.PathValue("ns"), r.PathValue("name"), r.URL.Query().Get("container"))
	})
}

func (a *awayAPI) cloudApps(w http.ResponseWriter, r *http.Request) {
	list, errs := a.svc.Apps(r.Context(), r.URL.Query().Get("fresh") == "true")
	a.s.writeJSON(w, http.StatusOK, map[string]any{"services": list, "errors": errs, "accounts": a.svc.AppAccounts()})
}

func (a *awayAPI) createCloudApp(w http.ResponseWriter, r *http.Request) {
	var n away.NewApp
	if !a.s.decode(w, r, &n) {
		return
	}
	noteDetail(r, cmp.Or(n.Name, n.Image))
	a.ok(w, a.svc.CreateApp(r.Context(), n))
}

func (a *awayAPI) changeCloudApp(w http.ResponseWriter, r *http.Request) {
	var c away.AppChange
	if !a.s.decode(w, r, &c) {
		return
	}
	noteDetail(r, a.svc.AppName(r.PathValue("id")))
	a.ok(w, a.svc.ChangeApp(r.Context(), r.PathValue("id"), c))
}

func (a *awayAPI) deleteCloudApp(w http.ResponseWriter, r *http.Request) {
	noteDetail(r, a.svc.AppName(r.PathValue("id")))
	a.ok(w, a.svc.DeleteApp(r.Context(), r.PathValue("id")))
}
