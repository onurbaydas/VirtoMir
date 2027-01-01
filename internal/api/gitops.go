package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/approval"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/envs"
	"github.com/onurbaydas/virtomir/internal/gitops"
)

// Machines from YAML files: of Git repositories this host watches, and handed over by the
// command-line client (internal/gitops, docs/gitops.md). All of it is for admins; the webhook
// checks a signature instead.

func (s *Server) gitopsRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/gitops/plan", s.planFiles)
	mux.HandleFunc("POST /api/v1/gitops/apply", s.applyFiles)
	mux.HandleFunc("GET /api/v1/gitops/export", s.exportFiles)
	mux.HandleFunc("GET /api/v1/gitops/sources", s.listGitSources)
	mux.HandleFunc("POST /api/v1/gitops/sources", s.addGitSource)
	mux.HandleFunc("PUT /api/v1/gitops/sources/{id}", s.saveGitSource)
	mux.HandleFunc("DELETE /api/v1/gitops/sources/{id}", s.removeGitSource)
	mux.HandleFunc("POST /api/v1/gitops/sources/{id}/check", s.checkGitSource)
	mux.HandleFunc("POST /api/v1/gitops/sources/{id}/apply", s.applyGitSource)
	mux.HandleFunc("POST /api/v1/gitops/sources/{id}/secret", s.newGitSecret)
	mux.HandleFunc("POST /api/v1/gitops-hooks/{id}", s.gitHook)
}

// RunGitOps looks at the repositories.
func (s *Server) RunGitOps(ctx context.Context) {
	if s.gitops != nil {
		s.gitops.Run(ctx)
	}
}

// gitopsHost gives internal/gitops, and workflows, the API of this host and the other members.
type gitopsHost struct {
	s      *Server
	detail string // for the activity log: whose work it is
}

func (h gitopsHost) Notice(subject, text string) { h.s.alerts.Notice(subject, text) }

func (h gitopsHost) Members() (self string, all []gitops.Member) {
	if h.s.cluster != nil {
		nodes, _ := h.s.cluster.Members()
		for _, n := range nodes {
			all = append(all, gitops.Member{ID: n.ID, Name: n.Name})
		}
		self = h.s.cluster.SelfID()
	}
	if len(all) == 0 {
		all = []gitops.Member{{ID: self, Name: orDefault(h.s.hostName, "this host")}}
	}
	return self, all
}

// errNeedsApproval: what a second person has to approve is never done on the word of a file or a workflow.
var errNeedsApproval = &httpError{http.StatusForbidden, "this needs a second administrator's approval, which files and workflows cannot ask for: do it on the machine's page"}

func (h gitopsHost) Call(ctx context.Context, by, hostID, method, path string, in, out any) error {
	id := auth.Identity{Name: by, Role: auth.Admin}
	if method == http.MethodGet {
		return h.s.callHost(ctx, id, hostID, method, path, in, out)
	}
	err := h.held(method, path, in)
	if err == nil {
		err = h.s.callHost(ctx, id, hostID, method, path, in, out)
	}
	e := activity.Entry{User: by, Method: method, Path: path, Status: http.StatusOK, Detail: h.detail}
	if h.s.cluster != nil && hostID != h.s.cluster.SelfID() {
		e.Path = "/api/v1/hosts/" + hostID + strings.TrimPrefix(path, "/api/v1")
	}
	if err != nil {
		e.Status, e.Error = http.StatusInternalServerError, err.Error()
		var he *httpError
		var se *cluster.StatusError
		if errors.As(err, &he) {
			e.Status = he.status
		} else if errors.As(err, &se) {
			e.Status = se.Code
		}
	}
	h.s.record(e)
	return err
}

// held: callHost goes around approvals, so they are asked here.
func (h gitopsHost) held(method, path string, in any) error {
	a := h.s.approvals
	if a == nil || !a.store.Policy().Enabled {
		return nil
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	r, err := http.NewRequest(method, path, nil)
	if err != nil {
		return err
	}
	_, pattern := a.mux.Handler(r)
	if len(a.store.Needs(approval.KindsOf(pattern, r.URL.Query(), body))) > 0 {
		return errNeedsApproval
	}
	return nil
}

func (s *Server) gitopsReady(w http.ResponseWriter) bool {
	if s.gitops == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "machines from files need a state folder"})
		return false
	}
	return true
}

func (s *Server) gitopsError(w http.ResponseWriter, err error) {
	status := 0
	var bad *gitops.Invalid
	var no *gitops.Refused
	switch {
	case errors.As(err, &bad):
		status = http.StatusUnprocessableEntity
	case errors.As(err, &no):
		status = http.StatusConflict
	case errors.Is(err, gitops.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, envs.ErrSignature):
		status = http.StatusUnauthorized
	default:
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, status, map[string]string{"error": err.Error()})
}

// FilesRequest is a set of YAML files and, to apply them, the plan that was looked at.
type FilesRequest struct {
	Files   map[string]string `json:"files"`
	Plan    string            `json:"plan,omitempty"`
	Confirm []string          `json:"confirm,omitempty"`
}

func (s *Server) readFiles(w http.ResponseWriter, r *http.Request) (q FilesRequest, files gitops.Files, ok bool) {
	if !s.gitopsReady(w) || !s.decode(w, r, &q) {
		return q, nil, false
	}
	files = gitops.Files{}
	for n, text := range q.Files {
		files[n] = []byte(text)
	}
	return q, files, true
}

func (s *Server) planFiles(w http.ResponseWriter, r *http.Request) {
	_, files, ok := s.readFiles(w, r)
	if !ok {
		return
	}
	p, err := s.gitops.PlanFiles(r.Context(), files)
	if err != nil {
		s.gitopsError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, p)
}

// exportFiles gives what is there now as YAML, to start a repository with.
func (s *Server) exportFiles(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w) {
		return
	}
	text, err := s.gitops.Export(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="machines.yaml"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(text)
}

func (s *Server) applyFiles(w http.ResponseWriter, r *http.Request) {
	q, files, ok := s.readFiles(w, r)
	if !ok {
		return
	}
	s.startApply(w, r, "Apply files", func(ctx context.Context, by string, report func(string)) (gitops.Run, error) {
		return s.gitops.ApplyFiles(ctx, files, gitops.Request{Plan: q.Plan, Confirm: q.Confirm}, by, report)
	})
}

func (s *Server) startApply(w http.ResponseWriter, r *http.Request, title string, f func(ctx context.Context, by string, report func(string)) (gitops.Run, error)) {
	by := identity(r).Name
	job := s.jobs.Start("gitops", title, func(ctx context.Context, report func(string)) (string, error) {
		defer s.live.Refresh()
		run, err := f(ctx, by, report)
		if err != nil {
			return "", err
		}
		for _, l := range run.Lines {
			if l.Bad {
				return "", errors.New(l.Text)
			}
		}
		return "", nil
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

// GitSources are the repositories and whether this host can read them.
type GitSources struct {
	Sources []gitops.View `json:"sources"`
	// Git: the git program is installed.
	Git bool `json:"git"`
}

func (s *Server) listGitSources(w http.ResponseWriter, _ *http.Request) {
	if !s.gitopsReady(w) {
		return
	}
	s.writeJSON(w, http.StatusOK, GitSources{Sources: s.gitops.List(), Git: s.hostSetup.Installed("git")})
}

// GitSource is a source to save. Without a token the kept one stays; an empty one removes it.
type GitSource struct {
	gitops.Source
	Token *string `json:"token,omitempty"`
}

func (s *Server) addGitSource(w http.ResponseWriter, r *http.Request) { s.putGitSource(w, r, "") }

func (s *Server) saveGitSource(w http.ResponseWriter, r *http.Request) {
	s.putGitSource(w, r, r.PathValue("id"))
}

func (s *Server) putGitSource(w http.ResponseWriter, r *http.Request, id string) {
	var b GitSource
	if !s.gitopsReady(w) || !s.decode(w, r, &b) {
		return
	}
	b.ID = id
	v, err := s.gitops.Save(b.Source, b.Token)
	if err != nil {
		s.gitopsError(w, err)
		return
	}
	noteDetail(r, v.Name)
	s.writeJSON(w, http.StatusOK, v)
}

func (s *Server) removeGitSource(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w) {
		return
	}
	if err := s.gitops.Remove(r.PathValue("id")); err != nil {
		s.gitopsError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkGitSource looks right now. What went wrong is in the answer's error field.
func (s *Server) checkGitSource(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w) {
		return
	}
	v, err := s.gitops.Check(r.Context(), r.PathValue("id"))
	if err != nil && v.ID == "" {
		s.gitopsError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

func (s *Server) applyGitSource(w http.ResponseWriter, r *http.Request) {
	var q gitops.Request
	if !s.gitopsReady(w) || !s.decode(w, r, &q) {
		return
	}
	v, err := s.gitops.View(r.PathValue("id"))
	if err != nil {
		s.gitopsError(w, err)
		return
	}
	noteDetail(r, v.Name)
	s.startApply(w, r, "Apply "+v.Name, func(ctx context.Context, by string, report func(string)) (gitops.Run, error) {
		return s.gitops.Apply(ctx, v.ID, q, by, report)
	})
}

func (s *Server) newGitSecret(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w) {
		return
	}
	secret, err := s.gitops.NewSecret(r.PathValue("id"))
	if err != nil {
		s.gitopsError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"secret": secret, "path": "/api/v1/gitops-hooks/" + r.PathValue("id")})
}

// gitHook is called by GitHub or GitLab after a push. It only makes VirtoMir look sooner.
func (s *Server) gitHook(w http.ResponseWriter, r *http.Request) {
	if !s.gitopsReady(w) {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 5<<20))
	if err != nil {
		s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "the call is too large"})
		return
	}
	provider, branch, secret := s.gitops.Hook(r.PathValue("id"))
	p, ok, err := envs.ParseHook(provider, secret, r.Header, body)
	if err != nil {
		if !errors.Is(err, envs.ErrSignature) {
			s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		s.gitopsError(w, err)
		return
	}
	if !ok || p.Branch != branch {
		s.writeJSON(w, http.StatusOK, map[string]string{"result": "nothing to do for this event"})
		return
	}
	s.gitops.Pushed(r.PathValue("id"))
	s.writeJSON(w, http.StatusAccepted, map[string]string{"result": "looking at it"})
}
