package api

import (
	"bufio"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/live"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Permissions on single objects (#64). guard asks allowed; the global roles come first and
// grants only add to them. A token with a scope is the other way round: it may do what its
// scope names, and only as far as its owner may.

func (s *Server) permissionRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/permissions", s.listPermissions)
	mux.HandleFunc("POST /api/v1/permissions", s.createPermission)
	mux.HandleFunc("PUT /api/v1/permissions/{id}", s.updatePermission)
	mux.HandleFunc("DELETE /api/v1/permissions/{id}", s.deletePermission)
	mux.HandleFunc("GET /api/v1/permissions/subjects", s.permissionSubjects)
	mux.HandleFunc("GET /api/v1/account/access", s.myAccess)
}

// need is the object a request is about and the relation it takes. ok is false for requests
// no grant covers: those stay with the global roles. Everything that could reach past the
// object (raw XML, host devices, other files as disks, moving it away) is left out on purpose.
func need(method, path string) (o perm.Object, relation string, ok bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/")
	get := method == http.MethodGet || method == http.MethodHead
	read := get && requiredRole(method, path) == auth.Viewer
	pick := func(kind, id string, rest []string, rules map[string]string) (perm.Object, string, bool) {
		if id == "" || slices.Contains(rest, "") || slices.Contains(rest, "..") {
			return perm.Object{}, "", false
		}
		o := perm.Object{Kind: kind, ID: id}
		if read {
			return o, perm.View, true
		}
		for pattern, rel := range rules {
			m, p, _ := strings.Cut(pattern, " ")
			if m == method && matches(p, rest) {
				return o, rel, true
			}
		}
		return perm.Object{}, "", false
	}
	switch {
	case len(parts) >= 2 && parts[0] == "domains":
		return pick(perm.Machine, parts[1], parts[2:], machineNeeds)
	case len(parts) >= 4 && parts[0] == "hypervisors" && parts[2] == "machines" && parts[1] != "" && parts[3] != "":
		return pick(perm.Machine, hypervisors.Key(parts[1], parts[3]), parts[4:], hypervisorNeeds)
	case len(parts) >= 3 && parts[0] == "servers" && parts[1] != "host": // each host calls itself "host"
		return pick(perm.Server, parts[1], parts[2:], serverNeeds)
	case len(parts) >= 3 && parts[0] == "storage" && parts[1] == "pools":
		return pick(perm.Pool, parts[2], parts[3:], poolNeeds)
	case len(parts) >= 2 && parts[0] == "networks" && parts[1] != "wifi":
		return pick(perm.Network, parts[1], parts[2:], networkNeeds)
	case parts[0] == "restore-sessions" || parts[0] == "backup-sessions" && len(parts) == 1:
		return perm.Object{Kind: perm.Cluster}, perm.Backup, true // a new machine, anywhere
	case parts[0] == "models" && len(parts) >= 1:
		return pick(perm.Models, perm.Models, parts[1:], modelNeeds)
	case len(parts) == 2 && parts[0] == "projects" && get:
		return pick(perm.Project, parts[1], nil, nil)
	}
	return perm.Object{}, "", false
}

// The writes (and consoles) a relation covers, below the object's path; * is one segment.
var (
	machineNeeds = map[string]string{
		"GET console/*": perm.Console, "HEAD console/*": perm.Console,
		"POST actions/*": perm.Operate, "PUT media": perm.Operate, "POST snapshots": perm.Operate,
		"POST snapshots/*/revert": perm.Operate, "POST backup": perm.Operate, "GET container/log": perm.Operate,
		"PUT settings": perm.Edit, "POST settings/preview": perm.Edit, "PUT autostart": perm.Edit, "POST rename": perm.Edit,
		"DELETE snapshots/*": perm.Edit, "PUT firewall": perm.Edit,
		"DELETE ":             perm.Delete,
		"GET backup-sessions": perm.Backup, "POST backup-sessions": perm.Backup, "GET backup-sessions/*": perm.Backup,
		"DELETE backup-sessions/*": perm.Backup, "GET backup-sessions/*/disks/*/extents": perm.Backup,
		"GET backup-sessions/*/disks/*/data": perm.Backup, "HEAD backup-sessions/*/disks/*/data": perm.Backup,
		"GET checkpoints": perm.Backup, "DELETE checkpoints/*": perm.Backup,
	}
	hypervisorNeeds = map[string]string{
		"GET console": perm.Console, "GET screen": perm.Console, "GET link": perm.Console,
		"POST actions/*": perm.Operate, "POST snapshots": perm.Operate, "POST snapshots/*/revert": perm.Operate, "POST backup": perm.Operate,
		"PUT hardware": perm.Edit, "DELETE snapshots/*": perm.Edit, "POST firewall": perm.Edit, "DELETE firewall/*": perm.Edit,
		"DELETE ": perm.Delete,
	}
	poolNeeds = map[string]string{
		"POST volumes": perm.Edit, "POST volumes/*/resize": perm.Edit, "POST upload": perm.Edit,
		"DELETE volumes/*": perm.Delete,
	}
	// Command lines, settings of units and logs can hold passwords: they take more than seeing.
	// Everything that is as good as root (files, users, a shell, new packages) stays with admins.
	serverNeeds = map[string]string{
		"GET system": perm.View, "GET units": perm.View, "GET packages": perm.View, "GET packages/updates": perm.View, "GET trial": perm.View,
		"GET units/*": perm.Operate, "GET processes": perm.Operate, "GET journal": perm.Operate,
		"POST units/*/actions/start": perm.Operate, "POST units/*/actions/stop": perm.Operate, "POST units/*/actions/restart": perm.Operate, "POST units/*/actions/reload": perm.Operate,
		"POST packages/upgrade": perm.Operate, "POST packages/security": perm.Operate,
	}
	// Asking the language models: what a program's token is for.
	modelNeeds = map[string]string{
		"POST v1/chat/completions": perm.Operate, "POST v1/completions": perm.Operate, "POST v1/embeddings": perm.Operate, "POST v1/responses": perm.Operate,
	}
	networkNeeds = map[string]string{
		"POST actions/*": perm.Operate, "PUT autostart": perm.Edit,
		"POST dhcp-hosts": perm.Edit, "DELETE dhcp-hosts/*": perm.Edit,
		"DELETE ": perm.Delete,
	}
)

func matches(pattern string, rest []string) bool {
	want := []string{}
	if pattern != "" {
		want = strings.Split(pattern, "/")
	}
	return slices.EqualFunc(want, rest, func(a, b string) bool { return a == "*" || a == b })
}

// rulesOf is what the caller's grants give; for a token with a scope, the scope.
func (s *Server) rulesOf(id auth.Identity) []perm.Rule {
	if id.Scope != nil {
		return id.Scope.Rules
	}
	// A token without a scope has its role and no more: its owner chose "viewer" on purpose.
	if s.perms == nil || id.Token != "" {
		return nil
	}
	rules := perm.For(s.perms.List(), id.Name, s.groupsOf(id.Name))
	if s.desktops != nil {
		granted := rules
		for _, d := range s.desktops.svc.Of(id.Name) { // the desktops they have now, as long as they may use the pool
			if d.UUID != "" && slices.Contains(perm.On(granted, s.desktops.poolObject(d.Pool), ""), perm.View) {
				rules = append(rules, perm.Rule{Object: perm.Object{Kind: perm.Machine, ID: d.UUID, Name: d.Name}, Relations: []string{perm.View, perm.Console}})
			}
		}
	}
	return rules
}

func (s *Server) relations(id auth.Identity, o perm.Object) []string {
	project := ""
	if o.Kind == perm.Machine {
		project = s.projectOf(o.ID)
	}
	return perm.On(s.rulesOf(id), o, project)
}

// lists are the requests somebody without a global role may make: their answers hold only
// what the caller may see.
func filteredList(method, path string) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	switch path {
	case "/api/v1/domains", "/api/v1/stream", "/api/v1/summary", "/api/v1/storage/pools", "/api/v1/networks", "/api/v1/account/access",
		"/api/v1/hypervisors", "/api/v1/hypervisors/machines", "/api/v1/servers":
		return true
	}
	job, ok := strings.CutPrefix(path, "/api/v1/jobs/") // its ID is a secret of who started it
	return ok && job != "" && !strings.Contains(job, "/")
}

// ownAccount: everyone manages their own tokens and second factor.
func ownAccount(path string) bool {
	return path == "/api/v1/tokens" || strings.HasPrefix(path, "/api/v1/tokens/") || strings.HasPrefix(path, "/api/v1/account/")
}

// allowed decides a request that needs the role least.
func (s *Server) allowed(id auth.Identity, method, path string, least auth.Role) bool {
	if id.Scope != nil {
		if least == auth.NoAccess || filteredList(method, path) {
			return true
		}
		o, rel, ok := need(method, path)
		return ok && slices.Contains(s.relations(id, o), rel) && s.allowed(id.Owner(), method, path, least)
	}
	if s.effectiveRole(id, path) >= least || s.selfService(id, method, path) || s.memberAllowed(id, method, path) {
		return true
	}
	if id.Role == auth.Member && (filteredList(method, path) || ownAccount(path)) {
		return true
	}
	o, rel, ok := need(method, path)
	return ok && slices.Contains(s.relations(id, o), rel)
}

// perObject reports whether another member has to decide: only it knows which project its
// machine is in. It checks the forwarded user in the same way.
func perObject(id auth.Identity, method, path string) bool {
	if id.Role < auth.Member {
		return false
	}
	_, _, ok := need(method, path)
	return ok || strings.HasPrefix(path, "/api/v1/domains/")
}

// raise lifts a user with a grant on the whole cluster to the role that says the same.
func (s *Server) raise(id auth.Identity) auth.Identity {
	if id.Scope != nil || id.Role >= auth.Operator || s.perms == nil {
		return id
	}
	r := perm.On(s.rulesOf(id), perm.Object{Kind: perm.Cluster}, "")
	switch {
	case slices.Contains(r, perm.Operate) && slices.Contains(r, perm.Console):
		id.Role = auth.Operator
	case slices.Contains(r, perm.View):
		id.Role = max(id.Role, auth.Viewer)
	}
	return id
}

// seesAll: no list has to be filtered for the caller.
func seesAll(id auth.Identity) bool { return id.Scope == nil && id.Role >= auth.Viewer }

// view tells how much of a machine the caller sees: all of it, its name and state (they may
// only open its console), or nothing.
func (s *Server) view(id auth.Identity) func(d virt.Domain) (virt.Domain, bool) {
	if seesAll(id) {
		return func(d virt.Domain) (virt.Domain, bool) { return d, true }
	}
	rules := s.rulesOf(id)
	mine := map[string]bool{}
	who := id
	if id.Scope != nil {
		who = id.Owner()
	}
	if s.projects != nil {
		for _, p := range s.projects.ProjectsFor(who.Name, s.groupsOf(who.Name)) {
			mine[p.ID] = true
		}
	}
	var owner func(virt.Domain) (virt.Domain, bool)
	if id.Scope != nil {
		owner = s.view(who)
	}
	return func(d virt.Domain) (virt.Domain, bool) {
		rel := perm.On(rules, perm.Object{Kind: perm.Machine, ID: d.UUID}, d.Project)
		if owner == nil && d.Project != "" && mine[d.Project] {
			return d, true
		}
		if len(rel) == 0 {
			return d, false
		}
		if owner != nil {
			var ok bool
			if d, ok = owner(d); !ok {
				return d, false
			}
		}
		if !slices.Contains(rel, perm.View) {
			d = virt.Domain{UUID: d.UUID, Name: d.Name, State: d.State, Kind: d.Kind}
		}
		return d, true
	}
}

// sees filters a list of pools or networks.
func (s *Server) sees(id auth.Identity, kind, name string) bool {
	may := slices.Contains(s.relations(id, perm.Object{Kind: kind, ID: name}), perm.View) ||
		slices.Contains(s.relations(id, perm.Object{Kind: perm.Cluster}), perm.Backup) // it has to say where a restore goes
	return seesAll(id) || may &&
		(id.Scope == nil || s.sees(id.Owner(), kind, name))
}

// seesServer: everything for an admin, for others what a grant or their token's scope names.
func (s *Server) seesServer(id auth.Identity, server string) bool {
	if id.Scope == nil && id.Role >= auth.Admin {
		return true
	}
	return slices.Contains(s.relations(id, perm.Object{Kind: perm.Server, ID: server}), perm.View) &&
		(id.Scope == nil || s.seesServer(id.Owner(), server))
}

// snapshotFor is a live snapshot with only the caller's machines, and nothing of the host.
func (s *Server) snapshotFor(id auth.Identity, raw []byte) []byte {
	var snap live.Snapshot
	if json.Unmarshal(raw, &snap) != nil {
		return nil
	}
	view, out := s.view(id), []live.DomainLive{}
	for _, d := range snap.Domains {
		v, ok := view(d.Domain)
		if !ok {
			continue
		}
		if v.VCPUs == 0 && d.Domain.VCPUs != 0 { // its name and state only
			d = live.DomainLive{}
		}
		d.Domain = v
		out = append(out, d)
	}
	b, err := json.Marshal(live.Snapshot{Time: snap.Time, Connected: snap.Connected, Domains: out})
	if err != nil {
		return nil
	}
	return b
}

// ---- The permissions themselves ------------------------------------------------------------

func (s *Server) noPerms(w http.ResponseWriter) bool {
	return s.absent(w, s.perms == nil, "permissions")
}

// listPermissions: ?kind=machine&id=… only those on one object.
func (s *Server) listPermissions(w http.ResponseWriter, r *http.Request) {
	if s.noPerms(w) {
		return
	}
	q, out := r.URL.Query(), []perm.Grant{}
	for _, g := range s.perms.List() {
		if k := q.Get("kind"); k == "" || g.Object.Kind == k && strings.EqualFold(g.Object.ID, q.Get("id")) {
			out = append(out, g)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"permissions": out})
}

func (s *Server) createPermission(w http.ResponseWriter, r *http.Request) {
	s.savePermission(w, r, "")
}

func (s *Server) updatePermission(w http.ResponseWriter, r *http.Request) {
	s.savePermission(w, r, r.PathValue("id"))
}

func (s *Server) savePermission(w http.ResponseWriter, r *http.Request, id string) {
	var g perm.Grant
	if s.noPerms(w) || !s.decode(w, r, &g) {
		return
	}
	g, err := g.Tidy()
	if err != nil {
		s.writeError(w, err)
		return
	}
	copied := r.URL.Query().Get("local") != ""
	if !copied {
		g.By, g.Created = identity(r).Name, time.Now().UTC()
		if id == "" {
			g.ID = perm.NewID()
			// A second grant for the same subject and object is a change of the first.
			for _, old := range s.perms.List() {
				if _, ends := old.Until(); !ends && old.Subject == g.Subject && old.Object.Kind == g.Object.Kind && old.Object.ID == g.Object.ID {
					id = old.ID
				}
			}
		}
	}
	method, path, status, save := http.MethodPost, "/api/v1/permissions", http.StatusCreated, s.perms.Create
	if id != "" {
		g.ID, method, path, status, save = id, http.MethodPut, "/api/v1/permissions/"+url.PathEscape(id), http.StatusOK, s.perms.Update
	}
	if err := save(g); err != nil {
		s.writeError(w, err)
		return
	}
	noteDetail(r, g.Subject.Kind+" "+g.Subject.Name+": "+strings.Join(g.Relations, ", ")+" on "+g.Object.Kind+" "+g.Object.Name)
	s.replicateToMembers(r, method, path, g)
	s.writeJSON(w, status, g)
}

func (s *Server) deletePermission(w http.ResponseWriter, r *http.Request) {
	if s.noPerms(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.perms.Delete(id); err != nil {
		s.writeError(w, err)
		return
	}
	s.replicateToMembers(r, http.MethodDelete, "/api/v1/permissions/"+url.PathEscape(id), nil)
	w.WriteHeader(http.StatusNoContent)
}

// permissionSubjects lists the users and groups to pick from: the host's own accounts and
// those the directory or single sign-on has brought.
func (s *Server) permissionSubjects(w http.ResponseWriter, _ *http.Request) {
	users, groups := map[string]bool{}, map[string]bool{}
	for file, into := range map[string]map[string]bool{"/etc/passwd": users, "/etc/group": groups} {
		f, err := os.Open(file)
		if err != nil {
			continue
		}
		for sc := bufio.NewScanner(f); sc.Scan(); {
			p := strings.Split(sc.Text(), ":")
			if len(p) < 4 {
				continue
			}
			if n, err := strconv.Atoi(p[2]); err == nil && n >= 1000 && n < 65000 {
				into[p[0]] = true
			}
		}
		f.Close()
	}
	if s.auth != nil {
		if ext := s.auth.External(); ext != nil {
			u, g := ext.Known()
			for _, n := range u {
				users[n] = true
			}
			for _, n := range g {
				groups[n] = true
			}
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"users": slices.Sorted(maps.Keys(users)), "groups": slices.Sorted(maps.Keys(groups))})
}

// MyAccess is what the caller may do beyond their role.
type MyAccess struct {
	Role  auth.Role   `json:"role"`
	Rules []perm.Rule `json:"rules"`
	// Machines of this host by UUID, with what project roles and permissions give together.
	Machines map[string][]string `json:"machines"`
}

func (s *Server) myAccess(w http.ResponseWriter, r *http.Request) {
	id := identity(r)
	out := MyAccess{Role: id.Role, Rules: s.rulesOf(id), Machines: map[string][]string{}}
	if out.Rules == nil {
		out.Rules = []perm.Rule{}
	}
	if doms, err := s.backend.ListDomains(); err == nil {
		for _, d := range doms {
			rel := perm.On(out.Rules, perm.Object{Kind: perm.Machine, ID: d.UUID}, d.Project)
			if id.Scope == nil && d.Project != "" {
				rel = append(rel, roleRelations(s.effectiveRole(id, "/api/v1/domains/"+d.UUID))...)
			}
			if len(rel) > 0 {
				slices.Sort(rel)
				out.Machines[d.UUID] = slices.Compact(slices.Clone(rel))
			}
		}
	}
	s.platformAccess(id, &out)
	s.writeJSON(w, http.StatusOK, out)
}

// roleRelations is what a role in a project gives on its machines.
func roleRelations(r auth.Role) []string {
	switch r {
	case auth.Admin:
		return perm.Relations
	case auth.Operator:
		return []string{perm.View, perm.Operate, perm.Console}
	case auth.Viewer:
		return []string{perm.View}
	}
	return nil
}
