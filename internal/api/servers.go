package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"golang.org/x/crypto/ssh"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/away"
	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hostsetup"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// The operating systems of servers (ADR-0087): this host ("host"), its machines ("vm-<uuid>",
// through the guest agent or a sign-in over SSH) and servers over SSH ("ssh-…"). All of it is
// root's work, so all of it, reading too, is for admins (requiredRole).

var sshUser = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

// serverSet keeps the connections and what the container drivers remember of each server.
type serverSet struct {
	reg *admin.Registry
	off bool

	mu      sync.Mutex
	remotes map[string]*admin.Remote
	engines map[string]*engines.Manager
	windows map[string]bool // by machine
	free    map[string]bool // machines whose SELinux does not confine the agent
}

func newServerSet(reg *admin.Registry, off bool) *serverSet {
	if reg == nil {
		reg, _ = admin.OpenRegistry("")
	}
	return &serverSet{reg: reg, off: off, remotes: map[string]*admin.Remote{}, engines: map[string]*engines.Manager{}, windows: map[string]bool{}, free: map[string]bool{}}
}

func (x *serverSet) forget(ids ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, id := range ids {
		if r := x.remotes[id]; r != nil {
			r.Close()
		}
		delete(x.remotes, id)
		delete(x.engines, id)
	}
	for id, r := range x.remotes {
		if r.Via != nil { // what it goes through may have changed
			r.Close()
			delete(x.remotes, id)
			delete(x.engines, id)
		}
	}
}

func (s *Server) remoteOf(e admin.Entry) *admin.Remote {
	x := s.servers
	x.mu.Lock()
	r := x.remotes[e.ID]
	x.mu.Unlock()
	if r != nil {
		return r
	}
	via, err := s.viaOf(e) // takes x.mu itself
	if err != nil {
		return &admin.Remote{Addr: e.Addr(), User: e.User, Config: func(string, string) (*ssh.ClientConfig, error) { return nil, err }}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if r = x.remotes[e.ID]; r == nil {
		r = &admin.Remote{Addr: e.Addr(), User: e.User, Sudo: e.Sudo, Config: s.hostSetup.ClientConfig, Via: via}
		x.remotes[e.ID] = r
	}
	return r
}

// viaOf is the connection e is reached through; nil: none.
func (s *Server) viaOf(e admin.Entry) (*admin.Remote, error) {
	if e.Via == "" {
		return nil, nil
	}
	find := func(id string) (admin.Entry, bool) {
		if id == e.ID {
			return e, true
		}
		return s.servers.reg.Find(func(o admin.Entry) bool { return o.ID == id })
	}
	if _, err := admin.Jumps(e.ID, func(id string) (string, bool) {
		o, ok := find(id)
		return o.Via, ok
	}); err != nil {
		return nil, err
	}
	o, _ := find(e.Via)
	return s.remoteOf(o), nil
}

// dialVia makes the sign-in of ctx go through via.
func dialVia(ctx context.Context, via *admin.Remote) context.Context {
	if via == nil {
		return ctx
	}
	return hostsetup.WithDialer(ctx, func(ctx context.Context, _, addr string) (net.Conn, error) {
		return admin.DialThrough(ctx, via, addr)
	})
}

// serverByID finds a server.
func (s *Server) serverByID(id string) (admin.Host, error) {
	if s.servers.off {
		return nil, &httpError{http.StatusForbidden, "Managing the operating systems of servers is turned off on this host (-server-admin=false)."}
	}
	if id == "host" {
		return admin.Local{}, nil
	}
	uuid, isVM := strings.CutPrefix(id, "vm-")
	if e, ok := s.servers.reg.Find(func(e admin.Entry) bool { return e.ID == id || isVM && e.VM == uuid }); ok {
		return s.remoteOf(e), nil
	}
	if !isVM {
		return nil, &httpError{http.StatusNotFound, "there is no such server"}
	}
	g, ok := s.backend.(admin.Agent)
	if !ok {
		return nil, &httpError{http.StatusNotImplemented, "the guest agent is not available"}
	}
	if s.guestExecOff {
		return nil, &httpError{http.StatusForbidden, "Running programs in machines is turned off on this host (-guest-exec=false). Add a sign-in over SSH for this machine instead."}
	}
	if s.windowsGuest(uuid) {
		return admin.Windows{Host: admin.Guest{Agent: g, UUID: uuid}}, nil
	}
	h := admin.Guest{Agent: g, UUID: uuid}
	if s.confinedGuest(h) {
		return nil, &httpError{http.StatusConflict, "SELinux in this machine lets the guest agent see little and change nothing, as Fedora and RHEL set it up. Sign in over SSH once, and everything here works."}
	}
	return h, nil
}

// enginesFor is the container engines the request is about: ?server= names another server than
// this host. Those are for admins, whoever may see this host's.
func (s *Server) enginesFor(w http.ResponseWriter, r *http.Request) (*engines.Manager, bool) {
	id := r.URL.Query().Get("server")
	if id == "" || id == "host" {
		return s.engines, true
	}
	if who := identity(r); who.Role < auth.Admin || who.Scope != nil {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "Containers of other servers are for administrators."})
		return nil, false
	}
	if r.Method != http.MethodGet {
		noteDetail(r, "on "+s.serverName(id))
	}
	if away.IsPlace(id) {
		m, err := s.away.svc.Engines(id)
		if err != nil {
			s.writeError(w, err)
		}
		return m, err == nil
	}
	h, err := s.serverByID(id)
	if err != nil {
		s.writeError(w, err)
		return nil, false
	}
	x := s.servers
	x.mu.Lock()
	defer x.mu.Unlock()
	m := x.engines[id]
	if m == nil {
		m = admin.Engines(h)
		m.Login = s.away.svc.Login
		x.engines[id] = m
	}
	return m, true
}

// canFollow: a guest agent hands a program's output over when it has ended, which a log that
// is followed never does.
func (s *Server) canFollow(r *http.Request) bool {
	id := r.URL.Query().Get("server")
	if id == "" || id == "host" || away.IsPlace(id) {
		return true
	}
	h, err := s.serverByID(id)
	_, ok := h.(admin.Streamer)
	return err == nil && ok
}

// windowsGuest asks a machine's agent once which system it runs in.
func (s *Server) windowsGuest(uuid string) bool {
	x := s.servers
	x.mu.Lock()
	win, asked := x.windows[uuid]
	x.mu.Unlock()
	if asked {
		return win
	}
	g, ok := s.backend.(GuestAgent)
	if !ok {
		return false
	}
	info, err := g.GuestInfo(uuid)
	if err != nil || info.OS == "" {
		return false
	}
	win = strings.Contains(info.OS, "Windows")
	x.mu.Lock()
	x.windows[uuid] = win
	x.mu.Unlock()
	return win
}

// confinedGuest: the machine's SELinux keeps the agent from what an administrator does. Half of
// the answers would be empty then, which looks like a server without services. Remembered only
// when it is not so: the machine's owner may allow it any time.
func (s *Server) confinedGuest(h admin.Guest) bool {
	x := s.servers
	x.mu.Lock()
	free := x.free[h.UUID]
	x.mu.Unlock()
	if free {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := h.Do(ctx, admin.Cmd{Argv: []string{"/bin/sh", "-c", `case $(cat /proc/self/attr/current 2>/dev/null) in *:virt_qemu_ga_t:*) [ -r /etc/shadow ] || echo confined ;; esac`}})
	if err != nil {
		return false // the question itself says what is wrong
	}
	if strings.TrimSpace(string(res.Out)) == "confined" {
		return true
	}
	x.mu.Lock()
	x.free[h.UUID] = true
	x.mu.Unlock()
	return false
}

func (s *Server) serverName(id string) string {
	if id == "host" {
		return cmp.Or(s.hostName, "this host")
	}
	uuid, isVM := strings.CutPrefix(id, "vm-")
	if isVM {
		if ds, err := s.backend.ListDomains(); err == nil {
			if i := slices.IndexFunc(ds, func(d virt.Domain) bool { return d.UUID == uuid }); i >= 0 {
				return ds[i].Name
			}
		}
	}
	if e, ok := s.servers.reg.Find(func(e admin.Entry) bool { return e.ID == id }); ok {
		return e.Name
	}
	return id
}

// serverRow is a server of the list. Way says how it is reached: local, agent or ssh; empty:
// not yet, and Hint says what is missing.
type serverRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"` // host, machine, server
	State   string `json:"state,omitempty"`
	Way     string `json:"way"`
	Address string `json:"address,omitempty"`
	User    string `json:"user,omitempty"`
	Entry   string `json:"entry,omitempty"` // the sign-in over SSH, to remove it
	Hint    string `json:"hint,omitempty"`
	Watched bool   `json:"watched"`
	// Seen is what the last look found, where it is watched.
	Seen *admin.Seen `json:"seen,omitempty"`
}

func (s *Server) serverRows() []serverRow {
	rows := []serverRow{{ID: "host", Name: cmp.Or(s.hostName, "This host"), Kind: "host", State: "running", Way: "local"}}
	entries := s.servers.reg.List()
	if ds, err := s.backend.ListDomains(); err == nil {
		for _, d := range ds {
			if d.Kind == "container" || d.Template {
				continue
			}
			row := serverRow{ID: "vm-" + d.UUID, Name: d.Name, Kind: "machine", State: string(d.State), Way: "agent"}
			if i := slices.IndexFunc(entries, func(e admin.Entry) bool { return e.VM == d.UUID }); i >= 0 {
				row.Way, row.Address, row.User, row.Entry = "ssh", entries[i].Address, entries[i].User, entries[i].ID
			} else if s.guestExecOff {
				row.Way, row.Hint = "", "no-exec"
			}
			rows = append(rows, row)
		}
	}
	for _, e := range entries {
		if e.VM == "" {
			rows = append(rows, serverRow{ID: e.ID, Name: e.Name, Kind: "server", Way: "ssh", Address: e.Address, User: e.User, Entry: e.ID})
		}
	}
	watched := s.servers.reg.Watched()
	var seen []admin.Seen
	if s.watcher != nil {
		seen = s.watcher.Seen()
	}
	for i := range rows {
		rows[i].Watched = slices.Contains(watched, rows[i].ID)
		if j := slices.IndexFunc(seen, func(x admin.Seen) bool { return x.ID == rows[i].ID }); rows[i].Watched && j >= 0 {
			rows[i].Seen = &seen[j]
		}
	}
	return rows
}

func (s *Server) listServers(w http.ResponseWriter, r *http.Request) {
	id := identity(r)
	rows := slices.DeleteFunc(s.serverRows(), func(x serverRow) bool { return !s.seesServer(id, x.ID) })
	if id.Role < auth.Admin || id.Scope != nil {
		for i := range rows {
			rows[i].Address, rows[i].User, rows[i].Entry = "", "", ""
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"servers": rows, "off": s.servers.off})
}

type newServer struct {
	Name     string `json:"name"`
	Address  string `json:"address"`
	User     string `json:"user"`
	Password string `json:"password"`
	// Fingerprint is the SSH identity a person confirmed.
	Fingerprint string `json:"fingerprint"`
	VM          string `json:"vm"`
	// Via is the entry of the server it is reached through.
	Via string `json:"via"`
}

// addServer signs in with the password once, leaves this host's key there and keeps the
// address. An identity nobody confirmed yet comes back first, before the password is sent.
func (s *Server) addServer(w http.ResponseWriter, r *http.Request) {
	var b newServer
	if !s.decode(w, r, &b) {
		return
	}
	if s.servers.off {
		_, err := s.serverByID("host")
		s.writeError(w, err)
		return
	}
	b.Address, b.User, b.Name = strings.TrimSpace(b.Address), cmp.Or(strings.TrimSpace(b.User), "root"), strings.TrimSpace(b.Name)
	if u, host, ok := strings.Cut(b.Address, "@"); ok {
		b.User, b.Address = u, host
	}
	e := admin.Entry{Name: cmp.Or(b.Name, b.Address), Address: b.Address, User: b.User, VM: b.VM, Via: b.Via}
	host, _, err := net.SplitHostPort(e.Addr())
	if err != nil || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(b.Address, " \t\r\n'\"`$;/\\") || !sshUser.MatchString(b.User) {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "Give an address like 192.168.1.20 or server.example.com:2222, and a user name."})
		return
	}
	noteDetail(r, b.User+"@"+b.Address)
	if old, ok := s.servers.reg.Find(func(o admin.Entry) bool {
		return b.VM != "" && o.VM == b.VM || b.VM == "" && o.VM == "" && o.Addr() == e.Addr() && o.Via == e.Via
	}); ok {
		e.ID = old.ID // the same server again: a new password, or it was reinstalled
	}
	via, err := s.viaOf(e)
	if err != nil {
		s.writeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	ctx = dialVia(ctx, via)
	key, err := s.hostSetup.PublicKey(ctx, "virtomir@"+cmp.Or(s.hostName, "host"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	print, known, err := s.hostSetup.HostKey(ctx, e.Addr())
	if err != nil && !errors.Is(err, hostsetup.ErrChanged) {
		s.writeError(w, &httpError{http.StatusConflict, err.Error()})
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !known {
		if b.Fingerprint == "" {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Confirm the identity of this server.", "code": "fingerprint", "fingerprint": print})
			return
		}
		if err := s.hostSetup.Trust(ctx, e.Addr(), b.Fingerprint); err != nil {
			s.writeError(w, err)
			return
		}
	}
	if b.Password != "" {
		if err := s.hostSetup.CopyKeyAs(ctx, hostsetup.SSHTarget{User: b.User, Host: e.Addr()}, b.Password, key); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.servers.forget(e.ID)
	probe := func(sudo string) error {
		c := &admin.Remote{Addr: e.Addr(), User: e.User, Sudo: sudo, Config: s.hostSetup.ClientConfig, Via: via}
		defer c.Close()
		res, err := c.Do(ctx, admin.Cmd{Argv: []string{"id", "-u"}})
		if err == nil && strings.TrimSpace(string(res.Out)) != "0" {
			err = &httpError{http.StatusConflict, fmt.Sprintf("%s may not become root with sudo there: give root, or a user of the group sudo or wheel.", e.User)}
		}
		return err
	}
	if err = probe(""); err != nil && b.Password != "" && b.User != "root" {
		if err = probe(b.Password); err == nil {
			e.Sudo = b.Password
		}
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if e, err = s.servers.reg.Put(e); err != nil {
		s.writeError(w, err)
		return
	}
	s.servers.forget(e.ID, "vm-"+e.VM)
	id := e.ID
	if e.VM != "" {
		id = "vm-" + e.VM
	}
	s.writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Server) removeServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("server")
	e, _ := s.servers.reg.Find(func(e admin.Entry) bool { return e.ID == id })
	noteDetail(r, e.Name)
	if o, ok := s.servers.reg.Find(func(o admin.Entry) bool { return id != "" && o.Via == id }); ok {
		s.writeError(w, &httpError{http.StatusConflict, o.Name + " is reached through this server: remove that one first."})
		return
	}
	if err := s.servers.reg.Delete(id); err != nil {
		s.writeError(w, err)
		return
	}
	s.servers.forget(id, "vm-"+e.VM)
	w.WriteHeader(http.StatusNoContent)
}

// adminCall is one question to a server, or one change.
type adminCall func(ctx context.Context, h admin.Host, r *http.Request) (any, error)

// adminTimeout bounds a call; what takes longer is a job.
const adminTimeout = 90 * time.Second

func (s *Server) serverRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/servers", s.listServers)
	mux.HandleFunc("POST /api/v1/servers", s.addServer)
	mux.HandleFunc("DELETE /api/v1/servers/{server}", s.removeServer)
	mux.HandleFunc("POST /api/v1/servers/{server}/power/{action}", s.powerServer)
	mux.HandleFunc("POST /api/v1/servers/{server}/packages/{action}", s.packageJob)
	mux.HandleFunc("POST /api/v1/servers/{server}/software/{software}/{action}", s.softwareJob)
	mux.HandleFunc("GET /api/v1/servers/{server}/files/download", s.downloadServerFile)
	mux.HandleFunc("POST /api/v1/servers/{server}/files/upload", s.uploadServerFile)
	mux.HandleFunc("GET /api/v1/servers/{server}/shell", s.serverShell)
	mux.HandleFunc("PUT /api/v1/servers/{server}/watch", s.watchServer)
	mux.HandleFunc("GET /api/v1/servers/{server}/databases/{engine}/{database}/dump", s.dumpDatabase)
	mux.named("POST /api/v1/servers/{server}/trial", "endServerTrial", s.adminDo(s.endTrial))
	for _, c := range serverCalls {
		method, path, _ := strings.Cut(c.pattern, " ")
		mux.named(method+" /api/v1/servers/{server}"+path, c.name, s.serverCall(c))
	}
}

func (s *Server) serverCall(c serverCall) http.HandlerFunc {
	if c.job == nil {
		return s.adminDo(c.call)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("server")
		h, err := s.serverByID(id)
		if err != nil {
			s.writeError(w, err)
			return
		}
		name := s.serverName(id)
		noteDetail(r, "on "+name)
		r.Body = http.MaxBytesReader(w, r.Body, 2*admin.MaxText)
		title, work, err := c.job(r)
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.serverJob(w, title+" on "+name, h, work)
	}
}

func (s *Server) serverJob(w http.ResponseWriter, title string, h admin.Host, work serverWork) {
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("server", title, func(ctx context.Context, report func(string)) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
		defer cancel()
		return "", work(ctx, h, &reportLines{report: report})
	}))
}

// endTrial keeps a change that could have cut the server off, or undoes it. When the change
// moved a server that is reached over SSH, keeping it goes through the new address.
func (s *Server) endTrial(ctx context.Context, h admin.Host, r *http.Request) (any, error) {
	b, err := bodyOf[keepBody](r)
	if err != nil {
		return nil, err
	}
	id := r.PathValue("server")
	uuid, isVM := strings.CutPrefix(id, "vm-")
	e, ok := s.servers.reg.Find(func(e admin.Entry) bool { return e.ID == id || isVM && e.VM == uuid })
	if !b.Keep || b.Address == "" || !ok || b.Address == e.Address {
		return nil, admin.EndTrial(ctx, h, b.Keep)
	}
	next := e
	next.Address = b.Address
	via, err := s.viaOf(next)
	if err != nil {
		return nil, err
	}
	ctx = dialVia(ctx, via)
	print, known, err := s.hostSetup.HostKey(ctx, next.Addr())
	if err != nil {
		return nil, err
	}
	if !known {
		if !slices.Contains(s.hostSetup.KnownKeys(e.Addr()), print) {
			return nil, &httpError{http.StatusConflict, "Another server answers at " + b.Address + "."}
		}
		if err := s.hostSetup.Trust(ctx, next.Addr(), print); err != nil {
			return nil, err
		}
	}
	c := &admin.Remote{Addr: next.Addr(), User: next.User, Sudo: next.Sudo, Config: s.hostSetup.ClientConfig, Via: via}
	defer c.Close()
	if err := admin.EndTrial(ctx, c, true); err != nil {
		return nil, err
	}
	if _, err := s.servers.reg.Put(next); err != nil {
		return nil, err
	}
	s.servers.forget(e.ID, id)
	return nil, nil
}

// watchServer turns looking at a server for the alerts on or off.
func (s *Server) watchServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("server")
	var b struct {
		On bool `json:"on"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	h, err := s.serverByID(id)
	if err != nil && b.On {
		s.writeError(w, err)
		return
	}
	noteDetail(r, "on "+s.serverName(id))
	if err := s.servers.reg.SetWatched(id, b.On); err != nil {
		s.writeError(w, err)
		return
	}
	if b.On && s.watcher != nil {
		go s.watcher.Look(context.WithoutCancel(r.Context()), id, s.serverName(id), h, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

// RunConnections does what goes on by itself: devices expire, sites follow their machines.
func (s *Server) RunConnections(ctx context.Context) { s.connect.Run(ctx) }

// WatchServers looks at the watched servers until ctx ends.
func (s *Server) WatchServers(ctx context.Context) {
	if s.watcher == nil || s.servers.off {
		return
	}
	s.watcher.Run(ctx, s.servers.reg.Watched, func(id string) (admin.Host, string, error) {
		if uuid, ok := strings.CutPrefix(id, "vm-"); ok {
			ds, err := s.backend.ListDomains()
			i := slices.IndexFunc(ds, func(d virt.Domain) bool { return d.UUID == uuid })
			if err != nil || i < 0 || ds[i].State != virt.StateRunning {
				return nil, "", nil // the alerts about machines say when one is down
			}
		}
		h, err := s.serverByID(id)
		return h, s.serverName(id), err
	})
}

// ServersForAlerts adds the watched servers to what the alert rules look at.
func ServersForAlerts(w *admin.Watcher, o *alerts.Observation) {
	if !w.Looked() {
		return
	}
	o.Servers = []alerts.Server{}
	for _, x := range w.Seen() {
		o.Servers = append(o.Servers, alerts.Server{ID: x.ID, Name: x.Name, Down: x.Error, Failed: x.System.Failed, Disks: x.FullDisks(0), Certs: x.Certificates, Security: x.Security})
	}
}

// dumpDatabase streams a database; like a download, it is recorded.
func (s *Server) dumpDatabase(w http.ResponseWriter, r *http.Request) {
	db := r.PathValue("database")
	s.handOver(w, r, db+".sql.gz", func(h admin.Host, out io.Writer) error {
		return admin.Dump(r.Context(), h, r.PathValue("engine"), db, out)
	})
}

// adminDo finds the server, runs one call and answers with what it returns; nothing: 204.
func (s *Server) adminDo(call adminCall) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h, err := s.serverByID(r.PathValue("server"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		if r.Method != http.MethodGet {
			noteDetail(r, "on "+s.serverName(r.PathValue("server")))
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2*admin.MaxText)
		ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
		defer cancel()
		v, err := call(ctx, h, r)
		switch {
		case errors.Is(err, admin.ErrChanged):
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "changed"})
		case errors.Is(err, context.DeadlineExceeded):
			s.writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "The server did not answer in time; what was started there may still run."})
		case err != nil:
			s.writeError(w, err)
		case v == nil:
			w.WriteHeader(http.StatusNoContent)
		default:
			s.writeJSON(w, http.StatusOK, v)
		}
	}
}

func (s *Server) powerServer(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("server") == "host" && r.URL.Query().Get("force") != "true" {
		// The machines of this host would go down with it, without being asked.
		if ds, err := s.backend.ListDomains(); err == nil {
			n := 0
			for _, d := range ds {
				if d.State == virt.StateRunning {
					n++
				}
			}
			if n > 0 {
				s.writeJSON(w, http.StatusConflict, map[string]any{"error": fmt.Sprintf("%d machines run on this host and would stop with it.", n), "code": "machines", "count": n})
				return
			}
		}
	}
	s.adminDo(func(ctx context.Context, h admin.Host, r *http.Request) (any, error) {
		return nil, admin.Power(ctx, h, r.PathValue("action"))
	})(w, r)
}

func (s *Server) serverShell(w http.ResponseWriter, r *http.Request) {
	h, err := s.serverByID(r.PathValue("server"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.serveTerminal(w, r, func(ctx context.Context) (engines.Terminal, error) {
		t, ok := h.(admin.Sheller)
		if !ok {
			return nil, admin.ErrNoTerminal
		}
		return t.Shell(ctx, nil)
	})
}

func (s *Server) downloadServerFile(w http.ResponseWriter, r *http.Request) {
	file := r.URL.Query().Get("path")
	s.handOver(w, r, path.Base(file), func(h admin.Host, out io.Writer) error { return admin.Download(r.Context(), h, file, out) })
}

// handOver gives something of a server away as a file. It is read as root, so it is recorded
// like a change.
func (s *Server) handOver(w http.ResponseWriter, r *http.Request, name string, from func(admin.Host, io.Writer) error) {
	h, err := s.serverByID(r.PathValue("server"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := &lateWriter{w: w, name: name}
	err = from(h, out)
	id := identity(r)
	entry := activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: r.URL.Path, Status: http.StatusOK, Detail: s.serverName(r.PathValue("server")) + ": " + name}
	if p := r.URL.Query().Get("path"); p != "" {
		entry.Detail = s.serverName(r.PathValue("server")) + ": " + p
	}
	if err != nil {
		entry.Status, entry.Error = http.StatusConflict, err.Error()
	}
	s.record(entry)
	switch {
	case err != nil && !out.started:
		s.writeError(w, err)
	case err != nil:
		panic(http.ErrAbortHandler) // half a file must not look like a whole one
	default:
		out.start()
	}
}

func (s *Server) uploadServerFile(w http.ResponseWriter, r *http.Request) {
	h, err := s.serverByID(r.PathValue("server"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	file := r.URL.Query().Get("path")
	noteDetail(r, s.serverName(r.PathValue("server"))+": "+file)
	switch err := admin.Upload(r.Context(), h, file, r.Body, r.URL.Query().Get("overwrite") == "true"); {
	case errors.Is(err, admin.ErrChanged):
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "exists"})
	case err != nil:
		s.writeError(w, err)
	default:
		s.writeJSON(w, http.StatusOK, map[string]string{"path": file})
	}
}

// reportLines hands a program's output to a job line by line.
type reportLines struct {
	report func(string)
	rest   string
}

func (l *reportLines) Write(p []byte) (int, error) {
	l.rest += string(p)
	for {
		i := strings.IndexAny(l.rest, "\r\n")
		if i < 0 {
			break
		}
		if t := strings.TrimSpace(l.rest[:i]); t != "" {
			l.report(t[:min(len(t), 300)])
		}
		l.rest = l.rest[i+1:]
	}
	return len(p), nil
}

func (s *Server) packageJob(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("server"), r.PathValue("action")
	h, err := s.serverByID(id)
	if err != nil {
		s.writeError(w, err)
		return
	}
	var b struct {
		Names []string `json:"names"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	titles := map[string]string{"install": "Install", "remove": "Remove", "purge": "Remove", "upgrade": "Update", "security": "Security updates", "autoremove": "Remove unused packages", "clean": "Clean the package cache"}
	what, ok := titles[action]
	if !ok {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "packages do not know " + action})
		return
	}
	if len(b.Names) > 0 {
		what += " " + strings.Join(b.Names[:min(len(b.Names), 3)], ", ")
	}
	name := s.serverName(id)
	noteDetail(r, name+": "+strings.Join(b.Names, " "))
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("packages", what+" on "+name, func(ctx context.Context, report func(string)) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		return "", admin.PackageJob(ctx, h, action, b.Names, &reportLines{report: report})
	}))
}

func (s *Server) softwareJob(w http.ResponseWriter, r *http.Request) {
	id, soft, action := r.PathValue("server"), r.PathValue("software"), r.PathValue("action")
	h, err := s.serverByID(id)
	if err != nil {
		s.writeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
	defer cancel()
	ps, err := admin.PackagesOf(ctx, h, soft)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if action != "install" && action != "remove" {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "software is installed or removed"})
		return
	}
	name := s.serverName(id)
	noteDetail(r, "on "+name)
	i := slices.IndexFunc(admin.Catalogue, func(c admin.Software) bool { return c.ID == soft })
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("packages", map[string]string{"install": "Install ", "remove": "Remove "}[action]+admin.Catalogue[i].Name+" on "+name, func(ctx context.Context, report func(string)) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		if action == "install" {
			if err := admin.PrepareSoftware(ctx, h, soft, &reportLines{report: report}); err != nil {
				return "", err
			}
		}
		if err := admin.PackageJob(ctx, h, action, ps, &reportLines{report: report}); err != nil || action == "remove" {
			return "", err
		}
		report("Starting it…")
		return "", admin.StartSoftware(ctx, h, soft)
	}))
}
