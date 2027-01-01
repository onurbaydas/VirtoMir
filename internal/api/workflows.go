package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/onurbaydas/virtomir/internal/virt"
	"github.com/onurbaydas/virtomir/internal/workflows"
)

// Workflows: steps in order, for admins (internal/workflows, docs/workflows.md). Another system
// starts one with its secret instead of a sign-in.

func (s *Server) workflowRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/workflows", s.listWorkflows)
	mux.HandleFunc("POST /api/v1/workflows", s.addWorkflow)
	mux.HandleFunc("PUT /api/v1/workflows/{id}", s.saveWorkflow)
	mux.HandleFunc("DELETE /api/v1/workflows/{id}", s.removeWorkflow)
	mux.HandleFunc("POST /api/v1/workflows/{id}/run", s.runWorkflow)
	mux.HandleFunc("POST /api/v1/workflows/{id}/secret", s.newWorkflowSecret)
	mux.HandleFunc("POST /api/v1/workflow-runs/{id}/stop", s.stopWorkflowRun)
	mux.HandleFunc("POST /api/v1/workflow-runs/{id}/answer", s.answerWorkflowRun)
	mux.HandleFunc("POST /api/v1/workflow-hooks/{id}", s.workflowHook)
}

// RunWorkflows starts workflows when their time comes.
func (s *Server) RunWorkflows(ctx context.Context) {
	if s.workflows != nil {
		s.workflows.Run(ctx)
	}
}

type workflowHost struct{ gitopsHost }

func (h workflowHost) Machine(ctx context.Context, uuid string) (m workflows.Machine, err error) {
	_, members := h.Members()
	var silent []string
	for _, n := range members {
		var r struct{ Domains []virt.Domain }
		if err := h.Call(ctx, "workflow", n.ID, http.MethodGet, "/api/v1/domains", nil, &r); err != nil {
			silent = append(silent, n.Name)
			continue
		}
		for _, d := range r.Domains {
			if strings.EqualFold(d.UUID, uuid) {
				return workflows.Machine{UUID: d.UUID, Name: d.Name, Host: n.ID, On: d.State != virt.StateShutoff && d.State != virt.StateCrashed}, nil
			}
		}
	}
	if len(silent) > 0 {
		return m, errors.New("the machine was not found, and these hosts do not answer: " + strings.Join(silent, ", "))
	}
	return m, errors.New("the machine does not exist any more")
}

func (s *Server) workflowsReady(w http.ResponseWriter) bool {
	if s.workflows == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "workflows need a state folder"})
		return false
	}
	return true
}

func (s *Server) workflowReply(w http.ResponseWriter, status int, v any, err error) {
	var bad *workflows.Invalid
	var no *workflows.Refused
	switch {
	case err == nil && v == nil:
		w.WriteHeader(http.StatusNoContent)
		return
	case err == nil:
		s.writeJSON(w, status, v)
		return
	case errors.As(err, &bad):
		status = http.StatusUnprocessableEntity
	case errors.As(err, &no):
		status = http.StatusConflict
	case errors.Is(err, workflows.ErrNotFound):
		status = http.StatusNotFound
	default:
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (s *Server) listWorkflows(w http.ResponseWriter, _ *http.Request) {
	if s.workflowsReady(w) {
		s.writeJSON(w, http.StatusOK, map[string]any{"workflows": s.workflows.List()})
	}
}

func (s *Server) addWorkflow(w http.ResponseWriter, r *http.Request) { s.putWorkflow(w, r, "") }

func (s *Server) saveWorkflow(w http.ResponseWriter, r *http.Request) {
	s.putWorkflow(w, r, r.PathValue("id"))
}

func (s *Server) putWorkflow(w http.ResponseWriter, r *http.Request, id string) {
	var b workflows.Workflow
	if !s.workflowsReady(w) || !s.decode(w, r, &b) {
		return
	}
	b.ID = id
	b, err := s.workflows.Save(b)
	noteDetail(r, b.Name)
	s.workflowReply(w, http.StatusOK, b, err)
}

func (s *Server) removeWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflowsReady(w) {
		s.workflowReply(w, 0, nil, s.workflows.Remove(r.PathValue("id")))
	}
}

func (s *Server) runWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflowsReady(w) {
		run, err := s.workflows.Start(r.PathValue("id"), identity(r).Name, "", "")
		s.workflowReply(w, http.StatusAccepted, run, err)
	}
}

func (s *Server) newWorkflowSecret(w http.ResponseWriter, r *http.Request) {
	if s.workflowsReady(w) {
		secret, err := s.workflows.NewSecret(r.PathValue("id"))
		s.workflowReply(w, http.StatusOK, map[string]string{"secret": secret, "path": "/api/v1/workflow-hooks/" + r.PathValue("id")}, err)
	}
}

func (s *Server) stopWorkflowRun(w http.ResponseWriter, r *http.Request) {
	if s.workflowsReady(w) {
		s.workflowReply(w, 0, nil, s.workflows.Stop(r.PathValue("id")))
	}
}

func (s *Server) answerWorkflowRun(w http.ResponseWriter, r *http.Request) {
	var b struct {
		GoOn bool `json:"goOn"`
	}
	if s.workflowsReady(w) && s.decode(w, r, &b) {
		s.workflowReply(w, 0, nil, s.workflows.Answer(r.PathValue("id"), identity(r).Name, b.GoOn))
	}
}

// workflowHook: nobody is signed in, the secret decides. What does not exist answers the same.
func (s *Server) workflowHook(w http.ResponseWriter, r *http.Request) {
	if !s.workflowsReady(w) {
		return
	}
	run, known, err := s.workflows.Called(r.PathValue("id"), r.Header.Get("X-VirtoMir-Secret"))
	if !known {
		s.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "the secret is wrong"})
		return
	}
	s.workflowReply(w, http.StatusAccepted, map[string]string{"run": run.ID}, err)
}
