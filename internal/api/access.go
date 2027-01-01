package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/project"
)

type ctxKey int

const (
	identityKey ctxKey = iota
	detailKey          // *string: noteDetail
)

// identity is who made the request (always set behind guard; Admin "dev" without sign-in).
func identity(r *http.Request) auth.Identity {
	id, _ := r.Context().Value(identityKey).(auth.Identity)
	return id
}

// RoleOfWithProjects builds a roleOf function that falls back to auth.Member if the normal
// role is NoAccess and the user belongs to at least one project.
func RoleOfWithProjects(normal func(string) auth.Role, pj *project.Store, perms *perm.Store, groupsOf func(string) []string) func(string) auth.Role {
	return func(user string) auth.Role {
		var r auth.Role
		if normal != nil {
			r = normal(user)
		}
		if r == auth.NoAccess && (pj != nil || perms != nil) {
			var groups []string
			if groupsOf != nil {
				groups = groupsOf(user)
			}
			if hasGrants(perms, user, groups) {
				return auth.Member
			}
			if pj == nil {
				return r
			}
			if len(pj.ProjectsFor(user, groups)) > 0 {
				return auth.Member
			}
			if strings.Contains(user, "@") {
				short, _, _ := strings.Cut(user, "@")
				if len(pj.ProjectsFor(short, groups)) > 0 {
					return auth.Member
				}
			}
		}
		return r
	}
}

func hasGrants(perms *perm.Store, user string, groups []string) bool {
	return perms != nil && len(perm.For(perms.List(), user, groups)) > 0
}

// ExternalRoleFallback returns a roleFallback func for LDAP/OIDC external auth.
// When an external user or their directory groups belong to at least one project,
// they are granted auth.Member role. pj is a concrete *project.Store (safe when nil).
func ExternalRoleFallback(pj *project.Store, perms *perm.Store) func(user string, groups []string) auth.Role {
	return func(user string, groups []string) auth.Role {
		if hasGrants(perms, user, groups) {
			return auth.Member
		}
		if pj == nil {
			return auth.NoAccess
		}
		if len(pj.ProjectsFor(user, groups)) > 0 {
			return auth.Member
		}
		if strings.Contains(user, "@") {
			short, _, _ := strings.Cut(user, "@")
			if len(pj.ProjectsFor(short, groups)) > 0 {
				return auth.Member
			}
		}
		return auth.NoAccess
	}
}

// memberAllowed reports whether an endpoint is accessible to a Member (ADR-0060, ADR-0065).
func (s *Server) memberAllowed(id auth.Identity, method, path string) bool {
	if id.Role != auth.Member {
		return false
	}
	if path == "/api/v1/desktops/mine" || strings.HasPrefix(path, "/api/v1/desktops/mine/") {
		return true
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		if path == "/api/v1/domains" || path == "/api/v1/projects" || path == "/api/v1/catalog/blueprints" ||
			path == "/api/v1/catalog/requests" || path == "/api/v1/catalog/showback" {
			return true
		}
		// The buckets of their projects; the handlers check which those are.
		if path == "/api/v1/s3/buckets" || strings.HasPrefix(path, "/api/v1/s3/buckets/") {
			return true
		}
		if rest, ok := strings.CutPrefix(path, "/api/v1/projects/"); ok {
			return rest != "" && !strings.Contains(rest, "/")
		}
		if rest, ok := strings.CutPrefix(path, "/api/v1/catalog/blueprints/"); ok {
			return rest != "" && !strings.Contains(rest, "/")
		}
		if rest, ok := strings.CutPrefix(path, "/api/v1/catalog/requests/"); ok {
			return rest != "" && !strings.Contains(rest, "/")
		}
	case http.MethodPost:
		if path == "/api/v1/catalog/requests" {
			return true
		}
		if rest, ok := strings.CutPrefix(path, "/api/v1/catalog/requests/"); ok {
			for _, action := range []string{"/extend", "/approve", "/reject"} {
				if reqID, found := strings.CutSuffix(rest, action); found {
					return reqID != "" && !strings.Contains(reqID, "/")
				}
			}
		}
	case http.MethodDelete:
		if rest, ok := strings.CutPrefix(path, "/api/v1/catalog/requests/"); ok {
			return rest != "" && !strings.Contains(rest, "/")
		}
	}
	return false
}

// requiredRole is the least role a request needs. Reading is for viewers; running machines
// (power, console, media, snapshots) for operators; everything that creates, deletes or
// reconfigures is for admins.
func requiredRole(method, path string) auth.Role {
	switch {
	case path == "/api/v1/version" || strings.HasPrefix(path, "/api/v1/auth/"):
		return auth.NoAccess // public: the session probe and sign-in itself
	case strings.HasPrefix(path, "/api/v1/env-hooks/") && method == http.MethodPost:
		return auth.NoAccess // GitHub and GitLab: the handler checks the signature
	case strings.HasPrefix(path, "/api/v1/workflow-hooks/") && method == http.MethodPost:
		return auth.NoAccess // the handler checks the secret
	case strings.HasPrefix(path, "/api/v1/gitops-hooks/") && method == http.MethodPost:
		return auth.NoAccess // the same
	case strings.HasPrefix(path, "/api/v1/cluster/peer/"):
		return auth.NoAccess // host-to-host protocol; the handlers check the peer or the join secret
	case strings.HasPrefix(path, "/api/v1/tokens"), strings.HasPrefix(path, "/api/v1/account/"):
		return auth.Viewer // everyone manages their own tokens and second factor (handlers check ownership)
	case strings.HasPrefix(path, "/api/v1/approvals/") && method == http.MethodPost, strings.HasPrefix(path, "/api/v1/access/asks"),
		strings.HasPrefix(path, "/api/v1/access/timed/"):
		return auth.Viewer // everybody their own; the handlers check who may decide
	case path == "/api/v1/activity/verify", path == "/api/v1/compliance/checks/run",
		path == "/api/v1/attestation/check", path == "/api/v1/attestation/identity", path == "/api/v1/attestation/prove",
		strings.HasPrefix(path, "/api/v1/domains/") && strings.HasSuffix(path, "/attestation"):
		return auth.Operator
	case path == "/api/v1/servers" && (method == http.MethodGet || method == http.MethodHead):
		return auth.Viewer // who is no admin sees only what a grant names
	case path == "/api/v1/servers", strings.HasPrefix(path, "/api/v1/servers/"), // root on the servers
		path == "/api/v1/connections", strings.HasPrefix(path, "/api/v1/connections/"),
		strings.HasPrefix(path, "/api/v1/activity"), path == "/api/v1/signin-config", path == "/api/v1/quotas", path == "/api/v1/s3/endpoint",
		strings.HasPrefix(path, "/api/v1/permissions"), // who may do what
		path == "/api/v1/host/snmp",                    // the community
		path == "/api/v1/heartbeat",                    // the address is the check's key
		strings.HasPrefix(path, "/api/v1/twofactor/"),
		strings.HasPrefix(path, "/api/v1/storage/nvme/exports/"), // the secrets of offered disks
		path == "/api/v1/host/capture",                           // other people's network traffic
		strings.HasPrefix(path, "/api/v1/vmware"),
		strings.HasPrefix(path, "/api/v1/domains/") && (strings.Contains(path, "/backup-sessions") || strings.Contains(path, "/checkpoints")),
		strings.HasPrefix(path, "/api/v1/gitops/"),
		path == "/api/v1/workflows", strings.HasPrefix(path, "/api/v1/workflows/"), strings.HasPrefix(path, "/api/v1/workflow-runs/"), // scripts run as root
		strings.HasPrefix(path, "/api/v1/disk-keys"), // the keys of encrypted disks
		path == "/api/v1/backup-sessions", strings.HasPrefix(path, "/api/v1/restore-sessions"),
		path == "/api/v1/offsite/key", path == "/api/v1/archives", strings.HasPrefix(path, "/api/v1/remotes"), strings.HasPrefix(path, "/api/v1/clouds"),
		path == "/api/v1/business", strings.HasPrefix(path, "/api/v1/business/"), // customers, prices and invoices
		strings.HasPrefix(path, "/api/v1/domains/") && strings.HasSuffix(path, "/export"), // the contents of its disks
		strings.HasSuffix(path, "/guest/files"),                                           // any file of the machine, read as root
		strings.HasSuffix(path, "/files/download"),                                        // the contents of disk images
		strings.HasPrefix(path, "/api/v1/k8s/") && strings.HasSuffix(path, "/kubeconfig"): // cluster-admin of a Kubernetes cluster
		return auth.Admin // who may sign in and who may create what is the admins' business
	case method == http.MethodGet && (path == "/api/v1/traffic" || strings.HasPrefix(path, "/api/v1/traffic/")):
		return auth.Operator // who talks to whom; changes stay with admins
	case strings.HasPrefix(path, "/api/v1/containers/") && strings.HasSuffix(path, "/shell"):
		return auth.Admin // root in a container that mounts host folders is root on the host
	case strings.HasPrefix(path, "/api/v1/containers/") && strings.HasSuffix(path, "/logs"),
		strings.HasPrefix(path, "/api/v1/domains/") && strings.HasSuffix(path, "/container/log"):
		return auth.Operator // applications write their users' data and tokens there
	case path == "/api/v1/away" || strings.HasPrefix(path, "/api/v1/away/"):
		return auth.Admin // a cluster's sign-in usually may do everything there
	case path == "/api/v1/standby" || strings.HasPrefix(path, "/api/v1/standby/"):
		return auth.Admin // it spends money
	case strings.HasPrefix(path, "/api/v1/desktops/mine"):
		return auth.Viewer // everybody their own; the handlers ask who may have one
	case modelsPath(path) && method == http.MethodPost, path == "/api/v1/gpu/jobs" && method == http.MethodPost,
		strings.HasPrefix(path, "/api/v1/gpu/jobs/"): // the handlers ask for the owner
		return auth.Operator
	case strings.HasPrefix(path, "/api/v1/instant/looks"): // the data of a machine
		return auth.Admin
	case strings.HasPrefix(path, "/api/v1/instant/proofs/"): // pictures of a machine's screen
		return auth.Operator
	case strings.Contains(path, "/console/"), hypervisorScreen(path):
		return auth.Operator // a console is control over the machine
	// Self-service catalog (ADR-0065): ordering a machine, approving it, extending its
	// lease and cancelling an order is tenant work; the handlers decide who may do
	// what to whom (project membership, requester, admins). Blueprint and pricing
	// edits stay admin-only through the default below.
	case strings.HasPrefix(path, "/api/v1/catalog/requests") && method != http.MethodGet:
		return auth.Viewer
	case (strings.HasPrefix(path, "/api/v1/domains/") || strings.HasPrefix(path, "/api/v1/hypervisors/")) && strings.HasSuffix(path, "/project"):
		return auth.Operator // moving a machine into/out of a project: the handler checks both projects
	case method == http.MethodGet || method == http.MethodHead:
		return auth.Viewer
	case operatorWrite(method, path), sdnOperatorWrite(method, path):
		return auth.Operator
	}
	return auth.Admin
}

// contentDownloadPath reports whether the path is a content library version download
// (ADR-0063): /api/v1/content/items/{id}/versions/{vid}/download.
func contentDownloadPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/v1/content/items/")
	return ok && strings.Contains(rest, "/versions/") && strings.HasSuffix(rest, "/download")
}

// hypervisorScreen: a console, a screen or the way to one.
func hypervisorScreen(path string) bool {
	_, rest, ok := keyOfPath(path)
	return ok && strings.HasPrefix(path, "/api/v1/hypervisors/") && len(rest) == 1 && slices.Contains([]string{"console", "screen", "link"}, rest[0])
}

func operatorWrite(method, path string) bool {
	if rest, ok := strings.CutPrefix(path, "/api/v1/envs/"); ok {
		return method == http.MethodPost && strings.HasSuffix(rest, "/copies") // the handler asks the environment
	}
	if strings.HasPrefix(path, "/api/v1/env-copies/") {
		return true // the handlers ask for the owner
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/containers/"); ok {
		parts := strings.Split(rest, "/") // engine, id, actions, start
		return len(parts) == 4 && parts[2] == "actions" && method == http.MethodPost
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/hypervisors/"); ok && method == http.MethodPost {
		parts := strings.Split(rest, "/") // incus, machines, id, …
		return len(parts) > 3 && parts[1] == "machines" && (len(parts) == 5 && parts[3] == "actions" || len(parts) == 4 && parts[3] == "backup" ||
			parts[3] == "snapshots" && (len(parts) == 4 || len(parts) == 6 && parts[5] == "revert"))
	}
	rest, ok := strings.CutPrefix(path, "/api/v1/domains/")
	if !ok {
		if strings.HasPrefix(path, "/api/v1/content/items/") && (strings.HasSuffix(path, "/sync") || strings.HasSuffix(path, "/deploy")) && method == http.MethodPost {
			return true
		}
		return strings.HasPrefix(path, "/api/v1/alerts/") && strings.HasSuffix(path, "/ack")
	}
	parts := strings.Split(rest, "/") // uuid, …
	switch {
	case len(parts) == 3 && parts[1] == "actions" && method == http.MethodPost:
		return true
	case len(parts) == 2 && parts[1] == "media" && method == http.MethodPut:
		return true
	case len(parts) == 2 && parts[1] == "snapshots" && method == http.MethodPost:
		return true
	case len(parts) == 4 && parts[1] == "snapshots" && parts[3] == "revert" && method == http.MethodPost:
		return true
	case len(parts) == 2 && parts[1] == "backup" && method == http.MethodPost:
		return true
	}
	return false
}

// guard authenticates (session cookie, API token or a cluster peer vouching for its user),
// authorizes by role, rejects cross-site writes, forwards requests for other cluster members
// and records every change in the activity log.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peerID, isPeer, peerOK := s.peerIdentity(r)
		if !peerOK {
			s.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown cluster member"})
			return
		}
		unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead
		bearer, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Tokens and peers are not sent by browsers automatically, so they cannot be used for CSRF.
		if unsafe && !hasBearer && !isPeer && !sameOrigin(r) {
			s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request refused"})
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r) // the UI itself
			return
		}

		// /api/v1/hosts/<id>/…: this host serves its own ID, others are forwarded below.
		var member cluster.Node
		path := r.URL.Path
		if hostID, inner, ok := splitHost(path); ok {
			switch {
			case s.cluster == nil || hostID == s.cluster.SelfID():
				r.URL.Path, r.URL.RawPath, path = inner, "", inner
			case isPeer:
				s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "members do not forward for each other"})
				return
			case peerProtocol(inner):
				// The node-to-node protocol is never forwarded: forward signs the request with
				// this host's credential, and the member would take it for this host itself.
				s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "the cluster protocol is not forwarded"})
				return
			default:
				if member, ok = s.cluster.Member(hostID); !ok {
					s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such host in this cluster"})
					return
				}
				path = inner
			}
		}

		need := requiredRole(r.Method, path)
		id := auth.Identity{Name: "dev", Role: auth.Admin}
		switch {
		case isPeer:
			id = peerID
			if peerProtocol(path) && r.Header.Get(cluster.HeaderVia) != "" {
				// A user's request forwarded by a member is not the member speaking for itself,
				// even if an older member forwards it (defence in depth for the check above).
				s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "the cluster protocol is not forwarded"})
				return
			}
			if id.Role == auth.NoAccess && !strings.HasPrefix(path, "/api/v1/cluster/peer/") {
				// The host itself (not a vouched user) carries content library versions
				// host-to-host (ADR-0063): the subscriber's sync job downloads with its own
				// peer credential. An anonymous user without that credential never lands here.
				if contentDownloadPath(path) {
					id.Role = auth.Viewer // the download route is a viewer-level read; no more
				} else {
					s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "members may only call the cluster protocol on their own behalf"})
					return
				}
			}
		case s.auth != nil:
			var ok bool
			id, ok = s.authenticate(r, bearer, hasBearer)
			if !ok && need > auth.NoAccess {
				s.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
				return
			}
		}
		// ADR-0060: on machine-scoped routes the effective role is the global one raised to
		// the caller's role in the machine's project. selfService keeps using the global
		// role, so quotas behave exactly as before.
		id = s.raise(id)
		if !s.allowed(id, r.Method, path, need) && !(member.ID != "" && perObject(id, r.Method, path)) {
			s.writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "your role (" + id.Role.String() + ") may not do this; it needs " + need.String(),
			})
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), identityKey, id))

		if member.ID != "" {
			if !unsafe {
				s.forward(w, r, member, path, id)
				return
			}
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			s.forward(rec, r, member, path, id)
			s.record(activity.Entry{
				User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: r.URL.Path,
				Status: rec.status, Error: rec.errorMessage(),
			})
			return
		}

		if !unsafe || strings.HasPrefix(path, "/api/v1/auth/") || chatter(path) {
			next.ServeHTTP(w, r)
			return
		}
		// Anything changed outside VirtoMir since the last look is recorded as such first,
		// so this user's version shows only this user's change.
		s.captureConfig(path, "")
		var detail string
		r = r.WithContext(context.WithValue(r.Context(), detailKey, &detail))
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.Header().Get("Idempotent-Replayed") != "" {
			return // the answer of a write already done and recorded (replay.go)
		}
		if rec.status < 400 {
			s.captureConfig(path, id.Name)
		}
		s.record(activity.Entry{
			User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: path,
			Status: rec.status, Error: rec.errorMessage(), Detail: detail,
		})
	})
}

// noteMore adds to what is noted already.
func noteMore(r *http.Request, detail string) {
	if d, ok := r.Context().Value(detailKey).(*string); ok && *d != "" {
		detail = *d + ": " + detail
	}
	noteDetail(r, detail)
}

// noteDetail adds to this request's activity entry what its path does not say.
func noteDetail(r *http.Request, detail string) {
	if d, ok := r.Context().Value(detailKey).(*string); ok {
		if len(detail) > 500 {
			detail = strings.ToValidUTF8(detail[:500], "") + "…"
		}
		*d = detail
	}
}

// peerProtocol reports whether p, cleaned, is in the node-to-node namespace
// /api/v1/cluster/peer/, which only members speaking for themselves may call.
func peerProtocol(p string) bool {
	c := path.Clean(p)
	return c == "/api/v1/cluster/peer" || strings.HasPrefix(c, "/api/v1/cluster/peer/")
}

// chatter is member-to-member traffic every few seconds (HA heartbeats and definitions):
// not a change anybody made, so it stays out of the activity log.
func chatter(path string) bool {
	return modelsPath(path) || strings.HasPrefix(path, peerJournals) || path == peerAttest || path == "/api/v1/attestation/prove" || path == "/api/v1/cluster/peer/ha/heartbeat" || path == "/api/v1/cluster/peer/ha/replicas" ||
		// Thousands of pieces of one restore; its start and end are recorded.
		strings.HasPrefix(path, "/api/v1/restore-sessions/") && (strings.HasSuffix(path, "/data") || strings.HasSuffix(path, "/zero"))
}

// authenticate resolves an API token or the session cookie. A token's role is capped by
// its owner's current role, so removing someone from a group also disarms their tokens.
func (s *Server) authenticate(r *http.Request, bearer string, hasBearer bool) (auth.Identity, bool) {
	if hasBearer {
		if s.tokens == nil {
			return auth.Identity{}, false
		}
		tok, ok := s.tokens.Verify(bearer)
		if !ok {
			return auth.Identity{}, false
		}
		role := min(tok.Role, s.auth.RoleOf(tok.Owner))
		if role == auth.NoAccess {
			return auth.Identity{}, false
		}
		id := auth.Identity{Name: tok.Owner, Role: role, Token: tok.Name}
		if len(tok.Scope) > 0 {
			owner := s.raise(auth.Identity{Name: tok.Owner, Role: s.auth.RoleOf(tok.Owner)})
			id.Role, id.Scope = auth.Member, &auth.Scope{OwnerRole: owner.Role, Rules: tok.Scope}
		}
		return id, true
	}
	return s.auth.User(auth.SessionToken(r))
}

func (s *Server) record(e activity.Entry) {
	s.log.Info("api change", "user", e.User, "method", e.Method, "path", e.Path, "status", e.Status)
	if s.activity != nil {
		if err := s.activity.Add(e); err != nil {
			s.log.Warn("activity log", "err", err)
		}
	}
	s.traceChange(e)
}

// statusRecorder keeps the status and (for failures) the JSON error message.
type statusRecorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status >= 400 && r.body.Len() < 2048 {
		r.body.Write(b)
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush and Hijack (streams, WebSockets).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) errorMessage() string {
	if r.status < 400 {
		return ""
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(r.body.Bytes(), &e) == nil {
		return e.Error
	}
	return http.StatusText(r.status)
}

// ---- Tokens and activity endpoints --------------------------------------------------------

func (s *Server) accessRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/tokens", s.listTokens)
	mux.HandleFunc("POST /api/v1/tokens", s.createToken)
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", s.revokeToken)
	mux.HandleFunc("GET /api/v1/activity", s.listActivity)
	mux.HandleFunc("GET /api/v1/activity/siem", s.getSIEMConfig)
	mux.HandleFunc("PUT /api/v1/activity/siem", s.saveSIEMConfig)
}

// listTokens: your own tokens; admins add ?all=true to see everyone's.
func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"tokens": []auth.Token{}})
		return
	}
	id := identity(r)
	owner := id.Name
	if id.Role == auth.Admin && r.URL.Query().Get("all") == "true" {
		owner = ""
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tokens": s.tokens.List(owner), "fingerprint": s.fingerprint})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil || s.auth == nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "API tokens need sign-in to be enabled"})
		return
	}
	var b struct {
		Name    string `json:"name"`
		Role    string `json:"role"`    // viewer, operator, admin or backup
		TTLDays int    `json:"ttlDays"` // 0: no expiry
		// Scope narrows the token to these objects; the role does not count then.
		Scope []perm.Rule `json:"scope"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	id := identity(r)
	if id.Token != "" {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "tokens cannot create tokens; sign in to the web UI"})
		return
	}
	var role auth.Role
	if b.Role == "backup" {
		if len(b.Scope) == 0 { // every machine, their disks and nothing else
			b.Scope = []perm.Rule{{Object: perm.Object{Kind: perm.Cluster}, Relations: []string{perm.Backup}}}
		}
	} else if len(b.Scope) == 0 {
		var err error
		if role, err = auth.ParseRole(b.Role); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	secret, tok, err := s.tokens.Create(id, b.Name, role, time.Duration(b.TTLDays)*24*time.Hour, b.Scope...)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "secret": secret})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such token"})
		return
	}
	if err := s.tokens.Revoke(identity(r), r.PathValue("id")); err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listActivity: GET /api/v1/activity?limit=200&user=…&target=<uuid>&failed=true
func (s *Server) listActivity(w http.ResponseWriter, r *http.Request) {
	if s.activity == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"entries": []activity.Entry{}})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > activity.Keep {
		limit = 200
	}
	f := activity.Filter{User: q.Get("user"), Target: q.Get("target"), Failed: q.Get("failed") == "true"}
	entries := s.activity.List(limit, f)
	if q.Get("format") == "csv" {
		writeActivityCSV(w, entries)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// writeActivityCSV is the audit export: one row per change, oldest last like the list.
func writeActivityCSV(w http.ResponseWriter, entries []activity.Entry) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=virtomir-activity.csv")
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"time", "user", "token", "remote", "method", "path", "status", "error"})
	for _, e := range entries {
		_ = cw.Write([]string{e.Time.UTC().Format(time.RFC3339), e.User, e.Token, e.Remote, e.Method, e.Path, strconv.Itoa(e.Status), e.Error})
	}
	cw.Flush()
}

func (s *Server) getSIEMConfig(w http.ResponseWriter, r *http.Request) {
	if s.activity == nil || s.activity.SIEM() == nil {
		s.writeJSON(w, http.StatusOK, activity.SIEMConfig{})
		return
	}
	s.writeJSON(w, http.StatusOK, s.activity.SIEM().Config().Public())
}

func (s *Server) saveSIEMConfig(w http.ResponseWriter, r *http.Request) {
	var cfg activity.SIEMConfig
	if !s.decode(w, r, &cfg) {
		return
	}
	if s.activity == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "activity log disabled"})
		return
	}
	if err := cfg.Validate(); err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	// The secret is never sent to the browser, so "unchanged" comes back as hasSecret. It
	// stays only for the server it was entered for.
	if cfg.HasSecret && cfg.Secret == "" {
		if f := s.activity.SIEM(); f != nil {
			old := f.Config()
			if old.Target != cfg.Target || old.Username != cfg.Username {
				s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "enter the password or token again: the address or the user name changed"})
				return
			}
			cfg.Secret = old.Secret
		}
	}
	cfg.HasSecret = false
	if s.stateDir != "" {
		if err := activity.SaveSIEMConfig(filepath.Join(s.stateDir, SIEMConfigFile), cfg); err != nil {
			s.writeError(w, err)
			return
		}
	}
	f := s.activity.SIEM()
	if f == nil {
		f = activity.NewForwarder(cfg)
		s.activity.AttachSIEM(f)
	} else {
		f.SetConfig(cfg)
	}
	s.writeJSON(w, http.StatusOK, f.Config().Public())
}

// SIEMConfigFile holds the audit forwarding settings in -state-dir.
const SIEMConfigFile = "siem.json"
