package api

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/admin"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/instant"
)

// Files, mail, databases and single tables out of a backup (internal/instant/look.go): the
// machine runs without a network, and all of it is read through the guest agent.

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
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("instant-look", "Look inside a backup", func(ctx context.Context, report func(string)) (string, error) {
		id, err := a.svc.Look(ctx, req.Backup, by, a.lookAround, report)
		a.s.live.Refresh()
		return id, err
	}))
}

// inside is the system of a machine that runs from a backup.
func (a *instantAPI) inside(uuid string) (admin.Host, error) {
	h, err := a.s.serverByID("vm-" + uuid)
	if he := (*httpError)(nil); errors.As(err, &he) && he.status == http.StatusConflict {
		return nil, &httpError{http.StatusConflict, "SELinux in this system keeps the guest agent from reading what is in it, as Fedora and RHEL set it up. “Start now…” runs the backup with a console instead."}
	}
	return h, err
}

func (a *instantAPI) lookAround(ctx context.Context, uuid string, report func(string)) (in instant.Inside, err error) {
	h, err := a.inside(uuid)
	if err != nil {
		return in, err
	}
	if _, in.Windows = h.(admin.Windows); in.Windows {
		return in, nil
	}
	report("looking for mail…")
	if in.Mailboxes, err = admin.Mailboxes(ctx, h); err != nil {
		return in, err
	}
	engines, err := admin.ServersIn(ctx, h)
	if err != nil {
		return in, err
	}
	in.Databases, err = waitDatabases(ctx, engines, func(e string) (admin.DatabaseServer, error) { return admin.DatabasesOf(ctx, h, e) }, 3*time.Second, report)
	return in, err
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
	for _, e := range engines {
		f, ok := found[e]
		if !ok {
			f = instant.Found{Engine: e, Databases: []instant.FoundDatabase{}, Error: why[e]}
		}
		out = append(out, f)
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
	a.take(w, r, x, name, name, func(out io.Writer) error {
		return admin.DumpTable(r.Context(), h, engine, db, table, out)
	})
}

// take hands something out of a backup over as a file. It is somebody's data: taking it is
// recorded like a change.
func (a *instantAPI) take(w http.ResponseWriter, r *http.Request, x instant.Session, name, what string, from func(io.Writer) error) {
	out := &lateWriter{w: w, name: name}
	err := from(out)
	id := identity(r)
	e := activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: r.URL.Path, Status: http.StatusOK, Detail: "from the backup " + x.Machine.Backup + ": " + what}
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

func (a *instantAPI) lookFolder(w http.ResponseWriter, r *http.Request) {
	_, h, done, ok := a.opened(w, r)
	if !ok {
		return
	}
	defer done()
	files, err := admin.Folder(r.Context(), h, r.URL.Query().Get("path"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

// lookFile hands out a file, or with folder=1 a folder as .tar.gz.
func (a *instantAPI) lookFile(w http.ResponseWriter, r *http.Request) {
	x, h, done, ok := a.opened(w, r)
	if !ok {
		return
	}
	defer done()
	p, folder := r.URL.Query().Get("path"), r.URL.Query().Get("folder") == "1"
	name := path.Base(path.Clean("/" + p))
	if folder {
		name += ".tar.gz"
	}
	a.take(w, r, x, name, p, func(out io.Writer) error {
		switch _, win := h.(admin.Windows); {
		case win && folder:
			return &httpError{http.StatusConflict, "On Windows files are taken one by one."}
		case win:
			file, err := admin.WindowsPath(p)
			if err != nil {
				return err
			}
			g, ok := a.s.backend.(GuestFiler)
			if !ok {
				return errors.New("this host cannot copy files out of machines")
			}
			return g.GuestReadFile(r.Context(), x.Machine.UUID, file, out)
		case folder:
			return admin.TakeFolder(r.Context(), h, p, out)
		}
		return admin.Download(r.Context(), h, p, out)
	})
}

func (a *instantAPI) lookMessages(w http.ResponseWriter, r *http.Request) {
	_, h, done, ok := a.opened(w, r)
	if !ok {
		return
	}
	defer done()
	m, err := admin.MessagesOf(r.Context(), h, r.URL.Query().Get("path"), r.URL.Query().Get("search"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, m)
}

// lookMessage hands out one message, or without an id the whole mailbox.
func (a *instantAPI) lookMessage(w http.ResponseWriter, r *http.Request) {
	x, h, done, ok := a.opened(w, r)
	if !ok {
		return
	}
	defer done()
	box, id := r.URL.Query().Get("path"), r.URL.Query().Get("id")
	i := slices.IndexFunc(x.Mailboxes, func(m admin.Mailbox) bool { return m.Path == box })
	if i < 0 {
		a.fail(w, &httpError{http.StatusNotFound, "This mailbox is not in the backup."})
		return
	}
	if id != "" {
		a.take(w, r, x, "message.eml", box+" "+id, func(out io.Writer) error { return admin.TakeMessage(r.Context(), h, box, id, out) })
		return
	}
	m := x.Mailboxes[i]
	name := strings.NewReplacer("/", "-", " ", "").Replace(m.Who + "-" + cmp.Or(m.Folder, "inbox"))
	name += map[string]string{"maildir": ".tar.gz", "mbox": ".mbox.gz"}[m.Kind]
	a.take(w, r, x, name, box, func(out io.Writer) error { return admin.TakeMailbox(r.Context(), h, box, out) })
}
