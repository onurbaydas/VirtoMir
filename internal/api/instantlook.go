package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/instant"
)

// Databases and single tables out of a backup (internal/instant/look.go): the machine runs
// without a network, and its databases are read through the guest agent.

// databaseStart is how long a database server may take after its system: it repairs itself
// first, because the backup was taken while it ran.
const (
	databaseStart = 4 * time.Minute
	otherStart    = 30 * time.Second
)

func (a *instantAPI) look(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backup string `json:"backup"`
	}
	if !a.needs(w, r, auth.Admin) || !a.s.decode(w, r, &req) {
		return
	}
	by := identity(r).Name
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("instant-look", "Find the databases in a backup", func(ctx context.Context, report func(string)) (string, error) {
		id, err := a.svc.Look(ctx, req.Backup, by, a.findDatabases, report)
		a.s.live.Refresh()
		return id, err
	}))
}

// inside is the system of a machine that runs from a backup.
func (a *instantAPI) inside(uuid string) (admin.Host, error) {
	h, err := a.s.serverByID("vm-" + uuid)
	if he := (*httpError)(nil); errors.As(err, &he) && he.status == http.StatusConflict {
		return nil, &httpError{http.StatusConflict, "SELinux in this system keeps the guest agent from reading its databases, as Fedora and RHEL set it up. “Start now…” runs the backup with a console instead."}
	}
	if _, win := h.(admin.Windows); win {
		return nil, &httpError{http.StatusConflict, "Databases can be taken out of backups of Linux systems only. “Start now…” runs the backup with a console instead."}
	}
	return h, err
}

func (a *instantAPI) findDatabases(ctx context.Context, uuid string, report func(string)) ([]instant.Found, error) {
	h, err := a.inside(uuid)
	if err != nil {
		return nil, err
	}
	engines, err := admin.ServersIn(ctx, h)
	if err != nil {
		return nil, err
	}
	return waitDatabases(ctx, engines, func(e string) (admin.DatabaseServer, error) { return admin.DatabasesOf(ctx, h, e) }, 3*time.Second, report)
}

// waitDatabases asks every server in turn until all have answered. Once one has, the others
// get otherStart more: one that is installed but switched off never answers.
func waitDatabases(ctx context.Context, engines []string, ask func(string) (admin.DatabaseServer, error), every time.Duration, report func(string)) ([]instant.Found, error) {
	end := time.Now().Add(databaseStart)
	found := map[string]instant.Found{}
	why := map[string]string{}
	for len(found) < len(engines) {
		var open []string
		for _, e := range engines {
			if _, ok := found[e]; ok {
				continue
			}
			d, err := ask(e)
			if err != nil {
				why[e] = err.Error()
				open = append(open, e)
				continue
			}
			f := instant.Found{Engine: e, Version: d.Version, Databases: []instant.FoundDatabase{}}
			for _, x := range d.Databases {
				if !x.System || x.Name == "postgres" && x.Tables > 0 {
					f.Databases = append(f.Databases, instant.FoundDatabase{Name: x.Name, SizeBytes: x.Size, Tables: x.Tables})
				}
			}
			found[e] = f
			if soon := time.Now().Add(otherStart); soon.Before(end) {
				end = soon
			}
		}
		if len(open) == 0 || time.Now().After(end) {
			break
		}
		report("waiting for " + strings.Join(open, ", ") + "…")
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(every):
		}
	}
	out := []instant.Found{}
	var failed []string
	for _, e := range engines {
		f, ok := found[e]
		if !ok {
			f = instant.Found{Engine: e, Databases: []instant.FoundDatabase{}, Error: why[e]}
			failed = append(failed, e+": "+why[e])
		}
		out = append(out, f)
	}
	if len(found) == 0 && len(failed) > 0 {
		return nil, fmt.Errorf("the database server in the backup does not answer (%s)", strings.Join(failed, "; "))
	}
	return out, nil
}

// opened finds the machine of a request and keeps it on until done.
func (a *instantAPI) opened(w http.ResponseWriter, r *http.Request) (x instant.Session, h admin.Host, done func(), ok bool) {
	if !a.needs(w, r, auth.Admin) {
		return x, nil, nil, false
	}
	x, done, err := a.svc.OpenLook(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return x, nil, nil, false
	}
	if h, err = a.inside(x.Machine.UUID); err != nil {
		done()
		a.fail(w, err)
		return x, nil, nil, false
	}
	return x, h, done, true
}

func (a *instantAPI) lookTables(w http.ResponseWriter, r *http.Request) {
	_, h, done, ok := a.opened(w, r)
	if !ok {
		return
	}
	defer done()
	t, err := admin.TablesOf(r.Context(), h, r.PathValue("engine"), r.PathValue("database"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"tables": t})
}

func (a *instantAPI) lookDump(w http.ResponseWriter, r *http.Request) {
	x, h, done, ok := a.opened(w, r)
	if !ok {
		return
	}
	defer done()
	engine, db, table := r.PathValue("engine"), r.PathValue("database"), r.URL.Query().Get("table")
	name := x.Machine.Domain + "-" + db
	if table != "" {
		name += "-" + table
	}
	name += "-" + x.Machine.Created.Local().Format("20060102-1504") + map[bool]string{true: ".archive.gz", false: ".sql.gz"}[engine == "mongodb"]
	out := &lateWriter{w: w, name: name}
	err := admin.DumpTable(r.Context(), h, engine, db, table, out)
	// It is somebody's data: taking it is recorded like a change.
	id := identity(r)
	e := activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: r.URL.Path, Status: http.StatusOK, Detail: "from the backup " + x.Machine.Backup + ": " + name}
	if err != nil {
		e.Status, e.Error = http.StatusConflict, err.Error()
	}
	a.s.record(e)
	switch {
	case err != nil && !out.started:
		a.fail(w, err)
	case err != nil:
		panic(http.ErrAbortHandler) // half a file must not look like a whole one
	default:
		out.start()
	}
}
