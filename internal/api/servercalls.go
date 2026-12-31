package api

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/jobs"
)

// What can be asked of a server and changed on it, one line each: the route below
// /api/v1/servers/{server}, its name in the API's description, and the function of
// internal/admin behind it. Bodies and replies are described from their Go types.

type serverCall struct {
	pattern, name string
	call          adminCall
	reply, body   map[string]any
	// job instead of call: work that takes long, under a title.
	job func(r *http.Request) (title string, work serverWork, err error)
}

// serverWork tells w how it goes.
type serverWork func(ctx context.Context, h admin.Host, w io.Writer) error

// long is a change that goes on as a job.
func long[B any](pattern, name string, f func(*http.Request, B) (string, serverWork, error)) serverCall {
	return serverCall{pattern: pattern, name: name, body: schemaFor[B](), reply: schemaFor[jobs.Job](), job: func(r *http.Request) (string, serverWork, error) {
		b, err := bodyOf[B](r)
		if err != nil {
			return "", nil, err
		}
		return f(r, b)
	}}
}

// ask answers with what f returns.
func ask[T any](pattern, name string, f func(context.Context, admin.Host, *http.Request) (T, error)) serverCall {
	return serverCall{pattern: pattern, name: name, reply: schemaFor[T](), call: func(ctx context.Context, h admin.Host, r *http.Request) (any, error) {
		return f(ctx, h, r)
	}}
}

// asks answers with a list, under key.
func asks[T any](pattern, name, key string, f func(context.Context, admin.Host, *http.Request) ([]T, error)) serverCall {
	return serverCall{pattern: pattern, name: name, reply: listIn(key, schemaFor[T]()), call: func(ctx context.Context, h admin.Host, r *http.Request) (any, error) {
		l, err := f(ctx, h, r)
		if l == nil {
			l = []T{}
		}
		return map[string]any{key: l}, err
	}}
}

// tell changes something by the request's body.
func tell[B any](pattern, name string, f func(context.Context, admin.Host, *http.Request, B) error) serverCall {
	return serverCall{pattern: pattern, name: name, body: schemaFor[B](), call: func(ctx context.Context, h admin.Host, r *http.Request) (any, error) {
		b, err := bodyOf[B](r)
		if err == nil {
			err = f(ctx, h, r, b)
		}
		return nil, err
	}}
}

// act changes something that the path already names.
func act(pattern, name string, f func(context.Context, admin.Host, *http.Request) error) serverCall {
	return serverCall{pattern: pattern, name: name, call: func(ctx context.Context, h admin.Host, r *http.Request) (any, error) {
		return nil, f(ctx, h, r)
	}}
}

// plain is a question without parameters.
func plain[T any](f func(context.Context, admin.Host) (T, error)) func(context.Context, admin.Host, *http.Request) (T, error) {
	return func(ctx context.Context, h admin.Host, _ *http.Request) (T, error) { return f(ctx, h) }
}

// put is a change that its body says all of.
func put[B any](f func(context.Context, admin.Host, B) error) func(context.Context, admin.Host, *http.Request, B) error {
	return func(ctx context.Context, h admin.Host, _ *http.Request, b B) error { return f(ctx, h, b) }
}

func bodyOf[T any](r *http.Request) (T, error) {
	var v T
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil && err != io.EOF {
		return v, &httpError{http.StatusBadRequest, "invalid request body: " + err.Error()}
	}
	return v, nil
}

func number(s string, none int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return none
}

func query(r *http.Request, key string) string { return r.URL.Query().Get(key) }
func pidOf(r *http.Request) int                { return number(r.PathValue("pid"), 0) }

// textBody and the like are the small bodies and replies.
type (
	textBody struct {
		Text string `json:"text"`
	}
	zonesReply struct {
		Zones   []string `json:"zones"`
		Locales []string `json:"locales"`
	}
	usersReply struct {
		Users  []admin.User  `json:"users"`
		Groups []admin.Group `json:"groups"`
		Shells []string      `json:"shells"`
	}
	cronReply struct {
		Tables    []admin.CronTab `json:"tables"`
		Installed bool            `json:"installed"`
	}
	sysctlBody struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	moduleBody struct {
		Name string `json:"name"`
		Load bool   `json:"load"`
		Keep bool   `json:"keep"`
	}
	unitBody struct {
		Text     string `json:"text"`
		Override bool   `json:"override"`
	}
	signalBody struct {
		Signal string `json:"signal"`
	}
	niceBody struct {
		Nice int `json:"nice"`
	}
	shrinkBody struct {
		MiB int `json:"mib"`
	}
	modeBody struct {
		Mode string `json:"mode"`
	}
	keyBody struct {
		Key string `json:"key"`
	}
	groupBody struct {
		Members []string `json:"members"`
		Create  bool     `json:"create"`
	}
	storageBody = admin.StorageChange
	keepBody    struct {
		Keep bool `json:"keep"`
		// Address is where the server is from now on, when the change moved it.
		Address string `json:"address"`
	}
	banBody struct {
		Jail    string `json:"jail"`
		Address string `json:"address"`
		Ban     bool   `json:"ban"`
	}
	queryBody struct {
		Database string `json:"database"`
		Text     string `json:"text"`
	}
	restoreBody struct {
		Database string `json:"database"`
		Path     string `json:"path"`
	}
	shareBody struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	zoneBody struct {
		Text string `json:"text"`
		Hash string `json:"hash"`
	}
	settingsBody struct {
		Settings map[string]string `json:"settings"`
	}
	queueBody struct {
		Action string `json:"action"`
		ID     string `json:"id"`
	}
	projectsReply struct {
		Projects  []admin.Project `json:"projects"`
		Installed bool            `json:"installed"`
	}
	projectBody struct {
		Name string `json:"name"`
		Text string `json:"text"`
	}
	projectJob struct {
		Name   string `json:"name"`
		File   string `json:"file"`
		Action string `json:"action"`
	}
	runBody struct {
		Command string `json:"command"`
	}
	runReply struct {
		Output string `json:"output"`
		Code   int    `json:"code"`
	}
	fileBody struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Hash    string `json:"hash"`
	}
)

type (
	bg  = context.Context
	req = *http.Request
	on  = admin.Host
)

var serverCalls = []serverCall{
	ask("GET /system", "getServerSystem", plain(admin.Look)),
	tell("PUT /system", "setServerSystem", put(admin.SetGeneral)),
	ask("GET /zones", "listServerZones", func(ctx bg, h on, _ req) (zonesReply, error) {
		z, l, err := admin.Zones(ctx, h)
		return zonesReply{z, l}, err
	}),
	asks("GET /sysctl", "listServerSysctl", "settings", func(ctx bg, h on, r req) ([]admin.Sysctl, error) { return admin.Sysctls(ctx, h, query(r, "q")) }),
	tell("PUT /sysctl", "setServerSysctl", func(ctx bg, h on, _ req, b sysctlBody) error { return admin.SetSysctl(ctx, h, b.Key, b.Value) }),
	asks("GET /modules", "listServerModules", "modules", plain(admin.Modules)),
	tell("PUT /modules", "setServerModule", func(ctx bg, h on, _ req, b moduleBody) error { return admin.SetModule(ctx, h, b.Name, b.Load, b.Keep) }),

	asks("GET /units", "listServerUnits", "units", func(ctx bg, h on, r req) ([]admin.Unit, error) {
		return admin.Units(ctx, h, cmp.Or(query(r, "type"), "service"))
	}),
	ask("GET /units/{unit}", "getServerUnit", func(ctx bg, h on, r req) (admin.UnitDetail, error) { return admin.UnitOf(ctx, h, r.PathValue("unit")) }),
	tell("PUT /units/{unit}", "saveServerUnit", func(ctx bg, h on, r req, b unitBody) error {
		return admin.SaveUnit(ctx, h, r.PathValue("unit"), b.Text, b.Override)
	}),
	act("DELETE /units/{unit}", "deleteServerUnit", func(ctx bg, h on, r req) error { return admin.DeleteUnit(ctx, h, r.PathValue("unit")) }),
	act("POST /units/{unit}/actions/{action}", "serverUnitAction", func(ctx bg, h on, r req) error {
		return admin.UnitAction(ctx, h, r.PathValue("unit"), r.PathValue("action"))
	}),
	asks("GET /processes", "listServerProcesses", "processes", plain(admin.Processes)),
	tell("POST /processes/{pid}/signal", "signalServerProcess", func(ctx bg, h on, r req, b signalBody) error { return admin.Signal(ctx, h, pidOf(r), b.Signal) }),
	tell("PUT /processes/{pid}/priority", "reniceServerProcess", func(ctx bg, h on, r req, b niceBody) error { return admin.Renice(ctx, h, pidOf(r), b.Nice) }),

	ask("GET /journal", "getServerJournal", func(ctx bg, h on, r req) (admin.LogPage, error) {
		return admin.Journal(ctx, h, admin.LogQuery{Unit: query(r, "unit"), Priority: number(query(r, "priority"), -1), Text: query(r, "text"), Since: query(r, "since"), Until: query(r, "until"),
			Boot: query(r, "boot") == "true", Kernel: query(r, "kernel") == "true", After: query(r, "after"), Lines: number(query(r, "lines"), 0)})
	}),
	ask("GET /journal/size", "getServerJournalSize", func(ctx bg, h on, _ req) (textBody, error) {
		t, err := admin.JournalUse(ctx, h)
		return textBody{t}, err
	}),
	tell("POST /journal/shrink", "shrinkServerJournal", func(ctx bg, h on, _ req, b shrinkBody) error { return admin.Vacuum(ctx, h, b.MiB) }),
	asks("GET /logfiles", "listServerLogFiles", "files", plain(admin.LogFiles)),
	ask("GET /logfiles/tail", "tailServerLogFile", func(ctx bg, h on, r req) (textBody, error) {
		t, err := admin.TailLog(ctx, h, query(r, "path"), query(r, "text"), number(query(r, "lines"), 0))
		return textBody{t}, err
	}),

	asks("GET /packages", "listServerPackages", "packages", plain(admin.Installed)),
	asks("GET /packages/search", "searchServerPackages", "packages", func(ctx bg, h on, r req) ([]admin.Package, error) { return admin.Search(ctx, h, query(r, "q")) }),
	ask("GET /packages/updates", "listServerUpdates", func(ctx bg, h on, r req) (admin.Updates, error) {
		return admin.Waiting(ctx, h, query(r, "refresh") == "true")
	}),
	tell("PUT /packages/automatic", "setServerAutomaticUpdates", func(ctx bg, h on, _ req, b modeBody) error { return admin.SetAutomatic(ctx, h, b.Mode) }),
	asks("GET /repositories", "listServerRepositories", "repositories", plain(admin.Repos)),

	ask("GET /users", "listServerUsers", func(ctx bg, h on, _ req) (usersReply, error) {
		u, g, shells, err := admin.Accounts(ctx, h)
		return usersReply{u, g, shells}, err
	}),
	tell("POST /users", "createServerUser", func(ctx bg, h on, _ req, b admin.UserChange) error { return admin.SaveUser(ctx, h, b, true) }),
	tell("PUT /users/{user}", "changeServerUser", func(ctx bg, h on, r req, b admin.UserChange) error {
		b.Name = r.PathValue("user")
		return admin.SaveUser(ctx, h, b, false)
	}),
	act("DELETE /users/{user}", "deleteServerUser", func(ctx bg, h on, r req) error {
		return admin.DeleteUser(ctx, h, r.PathValue("user"), query(r, "files") == "true")
	}),
	asks("GET /users/{user}/keys", "listServerUserKeys", "keys", func(ctx bg, h on, r req) ([]string, error) { return admin.Keys(ctx, h, r.PathValue("user")) }),
	tell("POST /users/{user}/keys", "addServerUserKey", func(ctx bg, h on, r req, b keyBody) error {
		return admin.SetKey(ctx, h, r.PathValue("user"), b.Key, true)
	}),
	tell("POST /users/{user}/keys/delete", "deleteServerUserKey", func(ctx bg, h on, r req, b keyBody) error {
		return admin.SetKey(ctx, h, r.PathValue("user"), b.Key, false)
	}),
	tell("PUT /groups/{group}", "saveServerGroup", func(ctx bg, h on, r req, b groupBody) error {
		return admin.SaveGroup(ctx, h, r.PathValue("group"), b.Members, b.Create)
	}),
	act("DELETE /groups/{group}", "deleteServerGroup", func(ctx bg, h on, r req) error { return admin.DeleteGroup(ctx, h, r.PathValue("group")) }),

	ask("GET /cron", "listServerCron", func(ctx bg, h on, _ req) (cronReply, error) {
		l, has, err := admin.CronTabs(ctx, h)
		return cronReply{l, has}, err
	}),
	tell("PUT /cron/{user}", "saveServerCron", func(ctx bg, h on, r req, b textBody) error {
		return admin.SaveCron(ctx, h, r.PathValue("user"), b.Text)
	}),
	tell("PUT /timers", "saveServerTimer", put(admin.SaveTimer)),

	asks("GET /folder", "listServerFolder", "files", func(ctx bg, h on, r req) ([]admin.File, error) { return admin.Folder(ctx, h, query(r, "path")) }),
	ask("GET /text", "readServerText", func(ctx bg, h on, r req) (admin.Text, error) { return admin.ReadText(ctx, h, query(r, "path")) }),
	tell("PUT /text", "saveServerText", func(ctx bg, h on, r req, b fileBody) error {
		noteMore(r, b.Path)
		return admin.SaveText(ctx, h, b.Path, b.Content, b.Hash)
	}),
	ask("GET /text/version", "readServerTextVersion", func(ctx bg, h on, r req) (textBody, error) {
		t, err := admin.Version(ctx, h, query(r, "path"), query(r, "version"))
		return textBody{t}, err
	}),
	tell("POST /files", "changeServerFiles", func(ctx bg, h on, r req, b admin.FileChange) error {
		noteMore(r, strings.TrimSpace(b.Action+" "+strings.Join(b.Paths, " ")+" "+b.To))
		return admin.Change(ctx, h, b)
	}),

	asks("GET /software", "listServerSoftware", "software", plain(admin.Softwares)),
	asks("GET /sites", "listServerSites", "sites", plain(admin.Sites)),
	tell("PUT /sites", "saveServerSite", put(admin.SaveSite)),
	act("POST /sites/{site}/actions/{action}", "serverSiteAction", func(ctx bg, h on, r req) error {
		return admin.SiteAction(ctx, h, r.PathValue("site"), r.PathValue("action"))
	}),
	ask("GET /storage", "getServerStorage", plain(admin.StorageOf)),
	long("POST /storage", "changeServerStorage", func(r req, b storageBody) (string, serverWork, error) {
		noteMore(r, strings.Join(strings.Fields(b.Action+" "+b.Device+" "+strings.Join(b.Devices, " ")+" "+b.Path+" "+b.Group+" "+b.Name), " "))
		return "Disks: " + b.Action, func(ctx bg, h on, _ io.Writer) error { return admin.ChangeStorage(ctx, h, b) }, nil
	}),
	asks("GET /quotas", "listServerQuotas", "quotas", plain(admin.Quotas)),
	tell("PUT /quotas", "setServerQuota", put(admin.SetQuota)),

	ask("GET /network", "getServerNetwork", plain(admin.Networking)),
	tell("PUT /network", "setServerNetwork", func(ctx bg, h on, r req, b admin.NicChange) error {
		noteMore(r, b.Name)
		return admin.SetNic(ctx, h, b)
	}),
	ask("GET /trial", "getServerTrial", plain(admin.TrialOf)),
	ask("GET /firewall", "getServerFirewall", plain(admin.FirewallOf)),
	tell("POST /firewall", "changeServerFirewall", put(admin.ChangeFirewall)),

	ask("GET /ssh", "getServerSSH", plain(admin.SSHOf)),
	tell("PUT /ssh", "setServerSSH", put(admin.SetSSH)),
	asks("GET /jails", "listServerJails", "jails", plain(admin.Jails)),
	tell("POST /jails", "banOnServer", func(ctx bg, h on, r req, b banBody) error {
		noteMore(r, b.Jail+" "+b.Address)
		return admin.Ban(ctx, h, b.Jail, b.Address, b.Ban)
	}),
	asks("GET /certificates", "listServerCertificates", "certificates", plain(admin.Certificates)),
	long("POST /certificates", "getServerCertificate", func(r req, b admin.NewCertificate) (string, serverWork, error) {
		noteMore(r, strings.Join(b.Domains, " "))
		return "Certificate for " + strings.Join(b.Domains, ", "), func(ctx bg, h on, _ io.Writer) error { return admin.GetCertificate(ctx, h, b) }, nil
	}),
	long("POST /certificates/{name}/{action}", "serverCertificateAction", func(r req, _ struct{}) (string, serverWork, error) {
		n, a := r.PathValue("name"), r.PathValue("action")
		return "Certificate " + n + ": " + a, func(ctx bg, h on, _ io.Writer) error { return admin.CertificateAction(ctx, h, n, a) }, nil
	}),
	ask("GET /mac", "getServerMAC", plain(admin.MACOf)),
	tell("PUT /mac", "setServerMAC", put(admin.SetMAC)),
	asks("GET /scan", "scanServer", "findings", plain(admin.Scan)),

	ask("GET /databases/{engine}", "listServerDatabases", func(ctx bg, h on, r req) (admin.DatabaseServer, error) {
		return admin.DatabasesOf(ctx, h, r.PathValue("engine"))
	}),
	tell("POST /databases/{engine}", "changeServerDatabase", func(ctx bg, h on, r req, b admin.DatabaseChange) error {
		noteMore(r, strings.TrimSpace(b.Action+" "+b.Database+" "+b.User))
		return admin.ChangeDatabase(ctx, h, r.PathValue("engine"), b)
	}),
	{pattern: "POST /databases/{engine}/query", name: "queryServerDatabase", body: schemaFor[queryBody](), reply: schemaFor[admin.Rows](), call: func(ctx bg, h on, r req) (any, error) {
		b, err := bodyOf[queryBody](r)
		if err != nil {
			return nil, err
		}
		noteMore(r, b.Database+": "+b.Text)
		return admin.Query(ctx, h, r.PathValue("engine"), b.Database, b.Text)
	}},
	long("POST /databases/{engine}/restore", "restoreServerDatabase", func(r req, b restoreBody) (string, serverWork, error) {
		e := r.PathValue("engine")
		noteMore(r, b.Path+" → "+b.Database)
		return "Restore " + b.Database, func(ctx bg, h on, _ io.Writer) error { return admin.Restore(ctx, h, e, b.Database, b.Path) }, nil
	}),

	ask("GET /shares", "listServerShares", plain(admin.SharesOf)),
	tell("PUT /shares", "saveServerShare", put(admin.SaveShare)),
	act("DELETE /shares/{kind}", "deleteServerShare", func(ctx bg, h on, r req) error {
		return admin.DeleteShare(ctx, h, r.PathValue("kind"), query(r, "key"))
	}),
	tell("PUT /shares/password", "setServerSharePassword", func(ctx bg, h on, r req, b shareBody) error {
		noteMore(r, b.User)
		return admin.SambaPassword(ctx, h, b.User, b.Password)
	}),
	asks("GET /tunnels", "listServerTunnels", "tunnels", plain(admin.Tunnels)),
	tell("POST /tunnels", "createServerTunnel", put(admin.CreateTunnel)),
	{pattern: "POST /tunnels/{tunnel}/peers", name: "addServerTunnelPeer", body: schemaFor[admin.NewPeer](), reply: schemaFor[textBody](), call: func(ctx bg, h on, r req) (any, error) {
		b, err := bodyOf[admin.NewPeer](r)
		if err != nil {
			return nil, err
		}
		t, err := admin.AddPeer(ctx, h, r.PathValue("tunnel"), b)
		return textBody{t}, err
	}},
	tell("POST /tunnels/{tunnel}/peers/delete", "deleteServerTunnelPeer", func(ctx bg, h on, r req, b keyBody) error {
		return admin.RemovePeer(ctx, h, r.PathValue("tunnel"), b.Key)
	}),
	asks("GET /dns", "listServerDNSZones", "zones", plain(admin.DNSZones)),
	tell("POST /dns", "createServerZone", put(admin.CreateZone)),
	tell("PUT /dns/{zone}", "saveServerZone", func(ctx bg, h on, r req, b zoneBody) error {
		return admin.SaveZone(ctx, h, r.PathValue("zone"), b.Text, b.Hash)
	}),
	act("DELETE /dns/{zone}", "deleteServerZone", func(ctx bg, h on, r req) error { return admin.DeleteZone(ctx, h, r.PathValue("zone")) }),
	ask("GET /mail", "getServerMail", plain(admin.MailOf)),
	tell("PUT /mail", "setServerMail", func(ctx bg, h on, _ req, b settingsBody) error { return admin.SetMail(ctx, h, b.Settings) }),
	tell("POST /mail/queue", "changeServerMailQueue", func(ctx bg, h on, _ req, b queueBody) error { return admin.MailQueue(ctx, h, b.Action, b.ID) }),
	ask("GET /domain", "getServerDomain", plain(admin.DomainOf)),
	long("POST /domain", "changeServerDomain", func(r req, b admin.DomainChange) (string, serverWork, error) {
		noteMore(r, strings.TrimSpace(b.Action+" "+b.Name+b.Realm+" "+b.Group))
		return "Domain: " + b.Action, func(ctx bg, h on, _ io.Writer) error { return admin.ChangeDomain(ctx, h, b) }, nil
	}),
	ask("GET /ldap", "searchServerLDAP", func(ctx bg, h on, r req) (textBody, error) {
		t, err := admin.LDAP(ctx, h, query(r, "base"), query(r, "filter"))
		return textBody{t}, err
	}),
	tell("POST /ldap", "changeServerLDAP", func(ctx bg, h on, _ req, b textBody) error { return admin.ChangeLDAP(ctx, h, b.Text) }),

	ask("GET /projects", "listServerProjects", func(ctx bg, h on, _ req) (projectsReply, error) {
		l, has, err := admin.Projects(ctx, h)
		return projectsReply{l, has}, err
	}),
	tell("POST /projects", "createServerProject", func(ctx bg, h on, r req, b projectBody) error {
		noteMore(r, b.Name)
		return admin.NewProject(ctx, h, b.Name, b.Text)
	}),
	long("POST /projects/run", "runServerProject", func(r req, b projectJob) (string, serverWork, error) {
		noteMore(r, b.Name+" "+b.Action)
		return b.Name + ": " + b.Action, func(ctx bg, h on, w io.Writer) error {
			return admin.ProjectJob(ctx, h, admin.Project{Name: b.Name, File: b.File}, b.Action, w)
		}, nil
	}),
	asks("GET /projects/newer", "listServerNewerImages", "images", plain(admin.NewerImages)),
	{pattern: "POST /run", name: "runOnServer", body: schemaFor[runBody](), reply: schemaFor[runReply](), call: func(ctx bg, h on, r req) (any, error) {
		b, err := bodyOf[runBody](r)
		if err != nil {
			return nil, err
		}
		noteMore(r, b.Command)
		out, code, err := admin.Run(ctx, h, b.Command)
		return runReply{out, code}, err
	}},
}

func init() {
	const at = "/api/v1/servers"
	names := schemaFor[struct {
		Names []string `json:"names"`
	}]()
	list := listIn("servers", schemaFor[serverRow]())
	list["properties"].(map[string]any)["off"] = map[string]any{"type": "boolean", "description": "turned off on this host (-server-admin=false)"}
	responseSchemas["GET "+at] = list
	responseSchemas["POST "+at] = objOf(map[string]any{"id": map[string]any{"type": "string"}})
	typedBodies[at] = schemaFor[newServer]()
	typedBodies[at+"/{server}/packages/{action}"] = names
	for _, p := range []string{"/packages/{action}", "/software/{software}/{action}"} {
		responseSchemas["POST "+at+"/{server}"+p] = schemaFor[jobs.Job]()
	}
	for _, c := range serverCalls {
		method, path, _ := strings.Cut(c.pattern, " ")
		if c.reply != nil {
			responseSchemas[method+" "+at+"/{server}"+path] = c.reply
		}
		if c.body != nil {
			typedBodies[at+"/{server}"+path] = c.body
		}
	}
}
