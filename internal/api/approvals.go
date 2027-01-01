package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/approval"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/perm"
)

// A second person's approval for powerful actions, and rights that end by themselves
// (docs/approvals.md). wrap is the one place all writes pass: it sits behind the sign-in and the
// role check of guard and in front of the handlers, and asks the mux itself which route a
// request takes.

type approvalsAPI struct {
	s     *Server
	mux   *routeMux
	store *approval.Store
	asks  *askStore
	// admins lists who could approve now (a field for the tests).
	admins func() []string
}

func newApprovalsAPI(s *Server, mux *routeMux) *approvalsAPI {
	a := &approvalsAPI{s: s, mux: mux}
	a.admins = a.findAdmins
	file := func(name string) string {
		if s.stateDir == "" {
			return ""
		}
		return filepath.Join(s.stateDir, name)
	}
	var err error
	if a.store, err = approval.Open(file("approvals.sealed")); err != nil {
		s.log.Error("approvals: the settings could not be read, so NOTHING IS HELD until they are set again", "err", err)
		s.alerts.Notice("Approvals are off", "The approval settings of VirtoMir could not be read. Until an administrator sets them again, no action waits for a second person.")
	}
	a.asks = openAsks(file("access-requests.json"), s.log)
	return a
}

func (a *approvalsAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/approvals", a.listApprovals)
	mux.HandleFunc("GET /api/v1/approvals/policy", a.getApprovalPolicy)
	mux.HandleFunc("PUT /api/v1/approvals/policy", a.saveApprovalPolicy)
	mux.HandleFunc("GET /api/v1/approvals/{id}", a.getApproval)
	mux.HandleFunc("POST /api/v1/approvals/{id}/approve", a.approveRequest)
	mux.HandleFunc("POST /api/v1/approvals/{id}/refuse", a.refuseRequest)
	mux.HandleFunc("POST /api/v1/approvals/{id}/note", a.explainRequest)
	mux.HandleFunc("POST /api/v1/approvals/{id}/break-glass", a.breakGlass)
	mux.HandleFunc("POST /api/v1/approvals/{id}/acknowledge", a.acknowledgeRequest)

	mux.HandleFunc("GET /api/v1/access/timed", a.listTimedAccess)
	mux.HandleFunc("POST /api/v1/access/timed", a.giveTimedAccess)
	mux.HandleFunc("DELETE /api/v1/access/timed/{id}", a.endTimedAccess)
	mux.HandleFunc("POST /api/v1/access/asks", a.askForAccess)
	mux.HandleFunc("POST /api/v1/access/asks/{id}/{answer}", a.answerAccess)
}

// run lapses requests and ends timed rights.
func (a *approvalsAPI) run(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		a.sweep()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *approvalsAPI) sweep() {
	if err := a.store.Sweep(); err != nil {
		a.s.log.Warn("approvals", "err", err)
	}
	if a.s.perms == nil {
		return
	}
	for _, g := range a.s.perms.List() {
		if g.Over(time.Now()) {
			if err := a.s.perms.Delete(g.ID); err != nil {
				a.s.log.Warn("end a right", "id", g.ID, "err", err)
				continue
			}
			a.s.record(activity.Entry{User: "virtomir", Method: http.MethodDelete, Path: "/api/v1/access/timed/" + g.ID, Status: http.StatusNoContent, Detail: "ended by itself: " + grantText(g)})
		}
	}
}

// wrap holds what the policy names.
func (a *approvalsAPI) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || !a.store.Policy().Enabled {
			next.ServeHTTP(w, r)
			return
		}
		_, pattern := a.mux.Handler(r)
		if !approval.Watched(pattern) {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			a.s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "could not read the request: " + err.Error()})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		kinds := a.store.Needs(approval.KindsOf(pattern, r.URL.Query(), body))
		if len(kinds) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		a.hold(w, r, pattern, kinds, body)
	})
}

func (a *approvalsAPI) hold(w http.ResponseWriter, r *http.Request, pattern string, kinds []string, body []byte) {
	s, id := a.s, identity(r)
	refuse := func(status int, msg string) {
		s.writeJSON(w, status, map[string]string{"error": msg, "code": "approval"})
	}
	// Rights are looked up again when it runs; for somebody who signed in on another member
	// this host cannot do that. Copies of a change made there arrive with the next sync.
	if s.auth == nil || id.Via != "" {
		refuse(http.StatusForbidden, "this needs a second person's approval on "+cmp.Or(s.hostName, "this host")+": sign in there to ask for it")
		return
	}
	if len(body) > 0 && !strings.HasSuffix(pattern, "/xml") {
		if err := approval.Clear(body); err != nil {
			refuse(http.StatusBadRequest, err.Error())
			return
		}
	}
	req := approval.Request{Kinds: kinds, User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, URI: r.URL.RequestURI(), Body: body, Object: a.objectOf(r.URL.Path), Header: map[string]string{}}
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "+auth.TokenPrefix); ok && id.Token != "" {
		req.TokenID, _, _ = strings.Cut(bearer, "_")
	}
	for _, h := range []string{"Content-Type", "If-Match"} {
		if v := r.Header.Get(h); v != "" {
			req.Header[h] = v
		}
	}
	req, fresh, err := a.store.Hold(req)
	if err != nil {
		a.writeError(w, err)
		return
	}
	titles := make([]string, len(req.Kinds))
	for i, k := range req.Kinds {
		titles[i] = approval.TitleOf(k)
	}
	if fresh {
		s.alerts.Notice("Approval needed", req.User+" asks: "+strings.Join(titles, ", ")+" ("+req.Method+" "+approval.MaskURI(req.URI)+"). Look at it under Approvals.")
	}
	noteDetail(r, "held for approval, request "+req.ID)
	s.writeJSON(w, http.StatusPreconditionRequired, map[string]any{
		"error": "not done yet: another administrator has to approve this (" + strings.Join(titles, ", ") + "). It waits under Approvals", "code": "approval", "approval": req.ID, "expires": req.Expires,
	})
}

// objectOf names the machine a path is about.
func (a *approvalsAPI) objectOf(path string) string {
	parts := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/")
	if len(parts) < 2 {
		return ""
	}
	if parts[0] == "domains" {
		return a.machineName(parts[1])
	}
	return parts[len(parts)-1]
}

func (a *approvalsAPI) machineName(id string) string {
	if doms, err := a.s.backend.ListDomains(); err == nil {
		for _, d := range doms {
			if strings.EqualFold(d.UUID, id) {
				return d.Name
			}
		}
	}
	if a.s.hypervisors != nil {
		for _, m := range a.s.hypervisors.Tagged() {
			if hypervisors.Key(m.Hypervisor, m.ID) == id {
				return m.Name
			}
		}
	}
	return ""
}

// whoNow is the requester with the rights they have at this moment.
func (a *approvalsAPI) whoNow(req approval.Request) (auth.Identity, error) {
	s := a.s
	gone := errors.New(req.User + " has no access any more")
	if s.auth == nil {
		return auth.Identity{}, gone
	}
	role := s.auth.RoleOf(req.User)
	if role == auth.NoAccess {
		return auth.Identity{}, gone
	}
	id := auth.Identity{Name: req.User, Role: role}
	if req.Token != "" || req.TokenID != "" {
		if s.tokens == nil {
			return id, errors.New("the API token is gone")
		}
		all := s.tokens.List(req.User)
		i := slices.IndexFunc(all, func(t auth.Token) bool { return t.ID == req.TokenID })
		if i < 0 || all[i].Expires != nil && time.Now().After(*all[i].Expires) {
			return id, errors.New("the API token " + req.Token + " was revoked or has expired")
		}
		id.Token, id.Role = all[i].Name, min(all[i].Role, role)
		if len(all[i].Scope) > 0 {
			owner := s.raise(auth.Identity{Name: req.User, Role: role})
			id.Role, id.Scope = auth.Member, &auth.Scope{OwnerRole: owner.Role, Rules: all[i].Scope}
		}
	}
	return s.raise(id), nil
}

// perform runs a claimed request as who made it, with what they may do now.
func (a *approvalsAPI) perform(ctx context.Context, req approval.Request) (approval.Request, error) {
	s := a.s
	fail := func(status int, msg string) (approval.Request, error) {
		s.record(activity.Entry{User: req.User, Token: req.Token, Remote: req.Remote, Method: req.Method, Path: uriPath(req.URI), Status: status, Error: msg, Detail: "request " + req.ID})
		return a.store.Finish(req.ID, status, msg, "")
	}
	id, err := a.whoNow(req)
	if err != nil {
		return fail(http.StatusForbidden, err.Error())
	}
	r, err := http.NewRequestWithContext(context.WithoutCancel(ctx), req.Method, req.URI, bytes.NewReader(req.Body))
	if err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	r.RequestURI, r.RemoteAddr = req.URI, req.Remote
	for k, v := range req.Header {
		r.Header.Set(k, v)
	}
	path := r.URL.Path
	if !s.allowed(id, r.Method, path, requiredRole(r.Method, path)) {
		return fail(http.StatusForbidden, req.User+" may not do this any more")
	}
	detail := ""
	c := context.WithValue(context.WithValue(r.Context(), identityKey, id), detailKey, &detail)
	r = r.WithContext(c)
	s.captureConfig(path, "")
	rec := &quietWriter{header: http.Header{}, status: http.StatusOK}
	func() {
		defer func() {
			if p := recover(); p != nil {
				s.log.Error("an approved request panicked", "path", path, "panic", p)
				rec.status, rec.body = http.StatusInternalServerError, *bytes.NewBufferString(`{"error":"internal error"}`)
			}
		}()
		a.mux.ServeHTTP(rec, r)
	}()
	var answer struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rec.body.Bytes(), &answer)
	job := ""
	if rec.status == http.StatusAccepted {
		job = answer.ID
	}
	if rec.status >= 400 && answer.Error == "" {
		answer.Error = http.StatusText(rec.status)
	} else if rec.status < 400 {
		s.captureConfig(path, id.Name)
	}
	how := "approved by " + req.By
	if req.Glass {
		how = "WITHOUT a second person: " + req.Answer
	}
	s.record(activity.Entry{User: id.Name, Token: id.Token, Remote: req.Remote, Method: req.Method, Path: path, Status: rec.status, Error: answer.Error,
		Detail: strings.Trim(detail+"; "+how+" (request "+req.ID+")", "; ")})
	return a.store.Finish(req.ID, rec.status, answer.Error, job)
}

func uriPath(uri string) string { p, _, _ := strings.Cut(uri, "?"); return p }

// quietWriter keeps an answer nobody else is to see: only its status and error are told.
type quietWriter struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (q *quietWriter) Header() http.Header { return q.header }
func (q *quietWriter) WriteHeader(c int) {
	if !q.wrote {
		q.status, q.wrote = c, true
	}
}
func (q *quietWriter) Write(b []byte) (int, error) {
	q.wrote = true
	if room := 64<<10 - q.body.Len(); room > 0 {
		q.body.Write(b[:min(room, len(b))])
	}
	return len(b), nil
}

// ---- Requests ------------------------------------------------------------------------------

// ApprovalView is a held request without its secrets.
type ApprovalView struct {
	ID          string    `json:"id"`
	Kinds       []string  `json:"kinds"`
	User        string    `json:"user"`
	Token       string    `json:"token,omitempty"`
	Remote      string    `json:"remote,omitempty"`
	Method      string    `json:"method"`
	Path        string    `json:"path"`
	Object      string    `json:"object,omitempty"`
	Body        string    `json:"body,omitempty"` // secrets blanked out
	Fingerprint string    `json:"fingerprint"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
	Note        string    `json:"note,omitempty"`
	State       string    `json:"state"`
	By          string    `json:"by,omitempty"`
	Decided     time.Time `json:"decided,omitzero"`
	Answer      string    `json:"answer,omitempty"`
	Status      int       `json:"status,omitempty"`
	Error       string    `json:"error,omitempty"`
	Job         string    `json:"job,omitempty"`
	Glass       bool      `json:"glass,omitempty"`
	Seen        string    `json:"seen,omitempty"`
	Mine        bool      `json:"mine"`
	// Why the caller may not decide; empty: they may.
	Why string `json:"why,omitempty"`
}

func (a *approvalsAPI) view(r *http.Request, q approval.Request) ApprovalView {
	id := identity(r)
	v := ApprovalView{ID: q.ID, Kinds: q.Kinds, User: q.User, Token: q.Token, Remote: q.Remote, Method: q.Method, Path: approval.MaskURI(q.URI), Object: q.Object,
		Body: approval.Mask(q.Header["Content-Type"], q.Body), Fingerprint: q.Fingerprint, Created: q.Created, Expires: q.Expires, Note: q.Note, State: q.State,
		By: q.By, Decided: q.Decided, Answer: q.Answer, Status: q.Status, Error: q.Error, Job: q.Job, Glass: q.Glass, Seen: q.Seen, Mine: q.User == id.Name}
	if err := a.mayDecide(r, q); err != nil {
		v.Why = strings.TrimPrefix(err.Error(), "refused: ")
	}
	return v
}

// mayDecide: an administrator in person, and not the requester.
func (a *approvalsAPI) mayDecide(r *http.Request, q approval.Request) error {
	if err := inPerson(r); err != nil {
		return err
	}
	return a.store.Policy().Approver(identity(r).Name, q.User)
}

// inPerson: an administrator signed in to the web UI, not an API token.
func inPerson(r *http.Request) error {
	id := identity(r)
	switch {
	case id.Token != "" || id.Scope != nil:
		return &httpError{http.StatusForbidden, "an API token cannot do this; sign in to the web UI"}
	case id.Role < auth.Admin:
		return &httpError{http.StatusForbidden, "only administrators may do this"}
	}
	return nil
}

func (a *approvalsAPI) adminNow(r *http.Request) error {
	if err := inPerson(r); err != nil {
		return err
	}
	if id := identity(r); a.s.auth == nil || id.Via != "" {
		return &httpError{http.StatusForbidden, "sign in on this host to do this"}
	} else if a.s.auth.RoleOf(id.Name) < auth.Admin {
		return &httpError{http.StatusForbidden, "you are no administrator any more"}
	}
	return nil
}

func (a *approvalsAPI) writeError(w http.ResponseWriter, err error) {
	status := 0
	switch {
	case errors.Is(err, approval.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, approval.ErrInvalid):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, approval.ErrRefused):
		status = http.StatusConflict
	default:
		a.s.writeError(w, err)
		return
	}
	msg := strings.TrimPrefix(strings.TrimPrefix(err.Error(), "refused: "), "invalid: ")
	a.s.writeJSON(w, status, map[string]string{"error": msg})
}

// listApprovals: administrators see all, others their own.
func (a *approvalsAPI) listApprovals(w http.ResponseWriter, r *http.Request) {
	id, out := identity(r), []ApprovalView{}
	for _, q := range a.store.List() {
		if id.Role >= auth.Admin || q.User == id.Name && id.Scope == nil {
			v := a.view(r, q)
			v.Body = ""
			out = append(out, v)
		}
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"approvals": out, "enabled": a.store.Policy().Enabled})
}

func (a *approvalsAPI) getApproval(w http.ResponseWriter, r *http.Request) {
	id := identity(r)
	q, ok := a.store.Get(r.PathValue("id"))
	if !ok || id.Role < auth.Admin && (q.User != id.Name || id.Scope != nil) {
		a.writeError(w, approval.ErrNotFound)
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.view(r, q))
}

// ApprovalAnswer goes with every decision.
type ApprovalAnswer struct {
	// Fingerprint of the request that was shown: nothing else runs.
	Fingerprint string `json:"fingerprint,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func (a *approvalsAPI) answer(w http.ResponseWriter, r *http.Request, admin bool, f func(id string, b ApprovalAnswer) (approval.Request, error)) {
	var b ApprovalAnswer
	if !a.s.decode(w, r, &b) {
		return
	}
	if admin {
		if err := a.adminNow(r); err != nil {
			a.s.writeError(w, err)
			return
		}
	} else if id := identity(r); id.Token != "" || id.Via != "" {
		a.s.writeError(w, &httpError{http.StatusForbidden, "sign in to the web UI of this host to do this"})
		return
	}
	q, err := f(r.PathValue("id"), b)
	if err != nil {
		a.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.view(r, q))
}

func (a *approvalsAPI) approveRequest(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, true, func(id string, b ApprovalAnswer) (approval.Request, error) {
		q, err := a.store.Claim(id, b.Fingerprint, identity(r).Name, b.Reason)
		if err != nil {
			return q, err
		}
		noteDetail(r, q.User+": "+q.Method+" "+approval.MaskURI(q.URI))
		return a.perform(r.Context(), q)
	})
}

func (a *approvalsAPI) refuseRequest(w http.ResponseWriter, r *http.Request) {
	q, _ := a.store.Get(r.PathValue("id"))
	a.answer(w, r, q.User != identity(r).Name, func(id string, b ApprovalAnswer) (approval.Request, error) {
		noteDetail(r, b.Reason)
		return a.store.Refuse(id, identity(r).Name, b.Reason)
	})
}

func (a *approvalsAPI) explainRequest(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, false, func(id string, b ApprovalAnswer) (approval.Request, error) {
		return a.store.Explain(id, identity(r).Name, b.Reason)
	})
}

func (a *approvalsAPI) breakGlass(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, true, func(id string, b ApprovalAnswer) (approval.Request, error) {
		me := identity(r).Name
		q, err := a.store.Break(id, b.Fingerprint, me, b.Reason)
		if err != nil {
			return q, err
		}
		what := q.Method + " " + approval.MaskURI(q.URI)
		noteDetail(r, "WITHOUT a second person: "+what+": "+q.Answer)
		a.s.log.Error("BREAK GLASS: an action ran without a second person", "user", me, "request", what, "reason", q.Answer)
		a.s.alerts.Notice("BREAK GLASS: done without approval", me+" ran "+what+" without a second person. Reason: "+q.Answer+". Another administrator has to take note of it under Approvals.")
		return a.perform(r.Context(), q)
	})
}

func (a *approvalsAPI) acknowledgeRequest(w http.ResponseWriter, r *http.Request) {
	a.answer(w, r, true, func(id string, _ ApprovalAnswer) (approval.Request, error) {
		return a.store.Acknowledge(id, identity(r).Name)
	})
}

// ---- Policy --------------------------------------------------------------------------------

// ApprovalPolicy is the policy with what the page needs to offer it.
type ApprovalPolicy struct {
	approval.Policy
	All    []approval.Kind `json:"all"`
	Admins []string        `json:"admins"`
	// Why it cannot be switched on.
	Why string `json:"why,omitempty"`
}

func (a *approvalsAPI) policyView() ApprovalPolicy {
	v := ApprovalPolicy{Policy: a.store.Policy(), All: approval.Kinds, Admins: a.admins()}
	switch {
	case a.s.auth == nil:
		v.Why = "sign-in is off, so nobody can be told apart"
	case approval.People(v.Admins) < 2:
		v.Why = "there is only one administrator: nobody could approve. Add a second one first"
	}
	return v
}

func (a *approvalsAPI) getApprovalPolicy(w http.ResponseWriter, r *http.Request) {
	if identity(r).Role < auth.Admin {
		a.s.writeError(w, &httpError{http.StatusForbidden, "only administrators may see this"})
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.policyView())
}

func (a *approvalsAPI) saveApprovalPolicy(w http.ResponseWriter, r *http.Request) {
	var p approval.Policy
	if !a.s.decode(w, r, &p) {
		return
	}
	if err := inPerson(r); err != nil {
		a.s.writeError(w, err)
		return
	}
	if p.Enabled && a.s.auth == nil {
		a.s.writeError(w, &httpError{http.StatusConflict, "sign-in is off, so nobody can be told apart"})
		return
	}
	if _, err := a.store.SetPolicy(p, a.admins()); err != nil {
		a.writeError(w, err)
		return
	}
	state := "off"
	if p.Enabled {
		state = "on: " + strings.Join(p.Kinds, ", ")
	}
	noteDetail(r, "approvals "+state)
	a.s.writeJSON(w, http.StatusOK, a.policyView())
}

// findAdmins looks through the accounts of this host that can sign in, those a directory has
// brought, and whoever was here before. root is left out: it is an account people share.
func (a *approvalsAPI) findAdmins() []string {
	if a.s.auth == nil {
		return []string{}
	}
	names := map[string]bool{}
	if f, err := os.Open("/etc/passwd"); err == nil {
		for sc := bufio.NewScanner(f); sc.Scan(); {
			p := strings.Split(sc.Text(), ":")
			if len(p) >= 7 && len(p[2]) >= 4 && p[0] != "nobody" && !strings.HasSuffix(p[6], "nologin") && !strings.HasSuffix(p[6], "false") {
				names[p[0]] = true
			}
		}
		_ = f.Close()
	}
	if ext := a.s.auth.External(); ext != nil {
		users, _ := ext.Known()
		for _, u := range users {
			names[u] = true
		}
	}
	if a.s.activity != nil {
		for _, e := range a.s.activity.List(activity.Keep, activity.Filter{}) {
			if e.Path == "/api/v1/auth/login" && e.OK() {
				names[e.User] = true
			}
		}
	}
	out := []string{}
	for n := range names {
		if n != "" && n != "root" && a.s.auth.RoleOf(n) >= auth.Admin {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// ---- Rights for a limited time -------------------------------------------------------------

// Longest a right can be given for, and asked for.
const (
	longestGiven = 30 * 24 * time.Hour
	longestAsked = 7 * 24 * time.Hour
)

// AccessAsk is somebody asking for a right.
type AccessAsk struct {
	ID        string      `json:"id"`
	User      string      `json:"user"`
	Object    perm.Object `json:"object"`
	Relations []string    `json:"relations"`
	Minutes   int         `json:"minutes"`
	Reason    string      `json:"reason"`
	Created   time.Time   `json:"created"`
}

type askStore struct {
	mu   sync.Mutex
	path string
	list []AccessAsk
}

// TimedAccess is a right that ends.
type TimedAccess struct {
	perm.Grant
	Until time.Time `json:"until"`
}

func grantText(g perm.Grant) string {
	return g.Subject.Kind + " " + g.Subject.Name + ": " + strings.Join(g.Relations, ", ") + " on " + g.Object.Kind + " " + cmp.Or(g.Object.Name, g.Object.ID)
}

func (a *approvalsAPI) listTimedAccess(w http.ResponseWriter, r *http.Request) {
	id := identity(r)
	mine, asks := []TimedAccess{}, []AccessAsk{}
	if a.s.perms != nil {
		groups := a.s.groupsOf(id.Name)
		for _, g := range a.s.perms.List() {
			until, ok := g.Until()
			if !ok || g.Over(time.Now()) {
				continue
			}
			if id.Role >= auth.Admin || g.Subject.Kind == "user" && g.Subject.Name == id.Name || g.Subject.Kind == "group" && slices.Contains(groups, g.Subject.Name) {
				mine = append(mine, TimedAccess{g, until.UTC()})
			}
		}
	}
	for _, k := range a.asks.all() {
		if id.Role >= auth.Admin || k.User == id.Name {
			asks = append(asks, k)
		}
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"timed": mine, "asks": asks})
}

// timedRule checks what is asked for: one object, never the whole cluster.
func (a *approvalsAPI) timedRule(o perm.Object, relations []string) (perm.Rule, error) {
	rule, err := perm.Rule{Object: o, Relations: relations}.Tidy()
	if err != nil {
		return rule, err
	}
	if rule.Object.Kind == perm.Cluster {
		return rule, &httpError{http.StatusUnprocessableEntity, "rights for a limited time are for one machine, server, project, pool or network"}
	}
	if rule.Object.Kind == perm.Machine {
		name := a.machineName(rule.Object.ID)
		if name == "" {
			return rule, &httpError{http.StatusNotFound, "no such machine"}
		}
		rule.Object.Name = name
	}
	return rule, nil
}

func (a *approvalsAPI) grant(r *http.Request, sub perm.Subject, rule perm.Rule, until time.Time) (TimedAccess, error) {
	if a.s.perms == nil {
		return TimedAccess{}, &httpError{http.StatusNotImplemented, "permissions are not available on this host"}
	}
	g, err := perm.Grant{ID: perm.TimedID(until), Subject: sub, Rule: rule, By: identity(r).Name, Created: time.Now().UTC()}.Tidy()
	if err != nil {
		return TimedAccess{}, err
	}
	if err := a.s.perms.Create(g); err != nil {
		return TimedAccess{}, err
	}
	noteDetail(r, grantText(g)+" until "+until.UTC().Format(time.RFC3339))
	a.s.replicateToMembers(r, http.MethodPost, "/api/v1/permissions", g)
	return TimedAccess{g, time.Unix(until.Unix(), 0).UTC()}, nil
}

func (a *approvalsAPI) giveTimedAccess(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Subject   perm.Subject `json:"subject"`
		Object    perm.Object  `json:"object"`
		Relations []string     `json:"relations"`
		Until     time.Time    `json:"until"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := inPerson(r); err != nil {
		a.s.writeError(w, err)
		return
	}
	if d := time.Until(b.Until); d < time.Minute || d > longestGiven {
		a.s.writeError(w, &httpError{http.StatusUnprocessableEntity, "choose an end between one minute and 30 days from now"})
		return
	}
	rule, err := a.timedRule(b.Object, b.Relations)
	var g TimedAccess
	if err == nil {
		g, err = a.grant(r, b.Subject, rule, b.Until)
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusCreated, g)
}

// endTimedAccess: administrators, and everybody their own.
func (a *approvalsAPI) endTimedAccess(w http.ResponseWriter, r *http.Request) {
	id, key := identity(r), r.PathValue("id")
	if a.s.noPerms(w) {
		return
	}
	g, ok := a.s.perms.Get(key)
	_, timed := g.Until()
	if !ok || !timed || id.Role < auth.Admin && (id.Token != "" || g.Subject.Kind != "user" || g.Subject.Name != id.Name) {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such right"})
		return
	}
	if err := a.s.perms.Delete(key); err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, grantText(g))
	if id.Role >= auth.Admin {
		a.s.replicateToMembers(r, http.MethodDelete, "/api/v1/permissions/"+url.PathEscape(key), nil)
	}
	w.WriteHeader(http.StatusNoContent)
}
