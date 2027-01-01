package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/instant"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Machines started straight from backups, proofs of backups, and the comparison of backups
// (internal/instant). Looking is for viewers; the pictures and reports show a machine's screen
// and are for operators; everything else is for admins.
type instantAPI struct {
	s   *Server
	svc *instant.Service
}

func (a *instantAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/instant", a.overview)                                                   // viewer
	mux.HandleFunc("PUT /api/v1/instant/settings", a.putSettings)                                       // admin
	mux.HandleFunc("POST /api/v1/instant/sessions", a.start)                                            // admin
	mux.HandleFunc("POST /api/v1/instant/sessions/{id}/move", a.move)                                   // admin
	mux.HandleFunc("DELETE /api/v1/instant/sessions/{id}", a.discard)                                   // admin
	mux.HandleFunc("POST /api/v1/instant/prove", a.prove)                                               // admin
	mux.HandleFunc("POST /api/v1/instant/looks", a.look)                                                // admin
	mux.HandleFunc("GET /api/v1/instant/looks/{id}/databases/{engine}/{database}/tables", a.lookTables) // admin
	mux.HandleFunc("GET /api/v1/instant/looks/{id}/folder", a.lookFolder)                               // admin
	mux.HandleFunc("GET /api/v1/instant/looks/{id}/file", a.lookFile)                                   // admin
	mux.HandleFunc("GET /api/v1/instant/looks/{id}/messages", a.lookMessages)                           // admin
	mux.HandleFunc("GET /api/v1/instant/looks/{id}/message", a.lookMessage)                             // admin
	mux.HandleFunc("GET /api/v1/instant/looks/{id}/databases/{engine}/{database}/dump", a.lookDump)     // admin
	mux.HandleFunc("PUT /api/v1/instant/plans", a.putPlan)                                              // admin
	mux.HandleFunc("DELETE /api/v1/instant/plans/{id}", a.deletePlan)                                   // admin
	mux.HandleFunc("POST /api/v1/instant/plans/{id}/run", a.runPlan)                                    // admin
	mux.HandleFunc("GET /api/v1/instant/proofs/{id}/report", a.report)                                  // operator
	mux.HandleFunc("GET /api/v1/instant/proofs/{id}/screens/{n}", a.screen)                             // operator
	mux.HandleFunc("POST /api/v1/instant/senses/{machine}/fine", a.fine)                                // admin
}

// needs refuses a caller below role, whatever the table in access.go says.
func (a *instantAPI) needs(w http.ResponseWriter, r *http.Request, role auth.Role) bool {
	if id := identity(r); id.Role < role {
		a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "your role (" + id.Role.String() + ") may not do this; it needs " + role.String()})
		return false
	}
	return true
}

func (a *instantAPI) fail(w http.ResponseWriter, err error) {
	var in *instant.InputError
	switch {
	case errors.As(err, &in):
		err = &httpError{status: http.StatusUnprocessableEntity, msg: in.Message}
	case errors.Is(err, instant.ErrNotFound):
		err = &httpError{status: http.StatusNotFound, msg: err.Error()}
	case errors.Is(err, instant.ErrBusy):
		err = &httpError{status: http.StatusConflict, msg: err.Error()}
	}
	a.s.writeError(w, err)
}

func (a *instantAPI) overview(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Viewer) {
		return
	}
	looks := []instant.Session{}
	if identity(r).Role >= auth.Admin { // they name what is inside
		looks = a.svc.Looks()
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{
		"looks": looks, "settings": a.svc.Settings(), "sessions": a.svc.Sessions(), "plans": a.svc.Plans(), "proofs": a.svc.Proofs(), "senses": a.svc.Senses(),
	})
}

func (a *instantAPI) putSettings(w http.ResponseWriter, r *http.Request) {
	var st instant.Settings
	if !a.needs(w, r, auth.Admin) || !a.s.decode(w, r, &st) {
		return
	}
	if err := a.svc.SetSettings(st); err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.svc.Settings())
}

// start answers a job whose result is the new machine's UUID.
func (a *instantAPI) start(w http.ResponseWriter, r *http.Request) {
	var req instant.Request
	if !a.needs(w, r, auth.Admin) || !a.s.decode(w, r, &req) {
		return
	}
	if err := virt.CheckName("Machine", req.Name); err != nil {
		a.fail(w, err)
		return
	}
	by := identity(r).Name
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("instant", "Start "+req.Name+" from a backup", func(ctx context.Context, report func(string)) (string, error) {
		x, err := a.svc.Start(ctx, req, by, report)
		a.s.live.Refresh()
		return x.Machine.UUID, err
	}))
}

func (a *instantAPI) move(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Admin) {
		return
	}
	id := r.PathValue("id")
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("instant-move", "Move a machine out of its backup", func(ctx context.Context, report func(string)) (string, error) {
		return "", a.svc.Move(ctx, id, report)
	}))
}

func (a *instantAPI) discard(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Admin) {
		return
	}
	if err := a.svc.Discard(r.PathValue("id")); err != nil {
		a.fail(w, err)
		return
	}
	a.s.done(w, http.StatusNoContent, nil)
}

// prove proves one backup now; the job fails when the backup does.
func (a *instantAPI) prove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backup string `json:"backup"`
	}
	if !a.needs(w, r, auth.Admin) || !a.s.decode(w, r, &req) {
		return
	}
	by := identity(r).Name
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("proof", "Prove a backup", func(ctx context.Context, report func(string)) (string, error) {
		return a.svc.ProveBackup(ctx, req.Backup, by, report)
	}))
}

func (a *instantAPI) putPlan(w http.ResponseWriter, r *http.Request) {
	var p instant.Plan
	if !a.needs(w, r, auth.Admin) || !a.s.decode(w, r, &p) {
		return
	}
	p, err := a.svc.PutPlan(p)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, p)
}

func (a *instantAPI) deletePlan(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Admin) {
		return
	}
	if err := a.svc.DeletePlan(r.PathValue("id")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *instantAPI) runPlan(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Admin) {
		return
	}
	id, by := r.PathValue("id"), identity(r).Name
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("proof", "Prove backups", func(ctx context.Context, report func(string)) (string, error) {
		return a.svc.RunPlan(ctx, id, by, report)
	}))
}

func (a *instantAPI) report(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Operator) {
		return
	}
	p, err := a.svc.Proof(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="backup-proof-`+p.Started.Local().Format("2006-01-02")+"-"+p.ID+`.html"`)
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
	h.Set("X-Content-Type-Options", "nosniff")
	if err := a.svc.WriteReport(w, p.ID); err != nil {
		a.s.log.Warn("proof report", "err", err)
	}
}

func (a *instantAPI) screen(w http.ResponseWriter, r *http.Request) {
	if !a.needs(w, r, auth.Operator) {
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		n = -1
	}
	raw, err := a.svc.Screen(r.PathValue("id"), n)
	if err != nil {
		a.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(raw)
}

func (a *instantAPI) fine(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backup string `json:"backup"`
	}
	if !a.needs(w, r, auth.Admin) || !a.s.decode(w, r, &req) {
		return
	}
	if err := a.svc.Fine(r.PathValue("machine"), req.Backup); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
