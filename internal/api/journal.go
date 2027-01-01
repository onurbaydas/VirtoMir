package api

// Going back in time: every write of a protected machine is kept for a while (internal/journal).
// docs/go-back-in-time.md is the description for people.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/journal"
	"github.com/onurbaydas/virtomir/internal/virt"
)

type journalAPI struct {
	s *Server
	m *journal.Manager
}

// newJournalAPI opens the protections of the state folder; nil when the backend has no disks to
// mirror. An error says that a broken file was set aside.
func newJournalAPI(s *Server, dir string) (*journalAPI, error) {
	host, ok := s.backend.(journal.Host)
	if !ok || dir == "" {
		return nil, nil
	}
	m, err := journal.OpenManager(filepath.Join(dir, "journals.json"), s.hostName, host, s.log)
	m.Alert, m.CopyAlert = s.alerts.Protection, s.alerts.ProtectionCopy
	if s.cluster != nil {
		m.Members = journalMembers{s}
	}
	// Backups, snapshots and the like pause the recording.
	if b, ok := s.backend.(interface {
		OnHold(func(uuid string) (release func()))
	}); ok {
		b.OnHold(m.Hold)
	}
	return &journalAPI{s: s, m: m}, err
}

// Run keeps the machines protected until ctx ends.
func (a *journalAPI) Run(ctx context.Context) {
	if err := a.m.Run(ctx); err != nil {
		a.s.log.Error("continuous protection does not work", "err", err)
	}
}

func (a *journalAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/journals", a.listJournals)
	mux.HandleFunc("GET /api/v1/journals/foreign", a.foreignJournals)
	mux.HandleFunc("GET /api/v1/journals/colo", a.coloSupport)
	mux.HandleFunc("GET /api/v1/journals/pools", a.journalPools)
	mux.HandleFunc("POST /api/v1/journals/take", a.takeJournal)
	mux.HandleFunc("DELETE /api/v1/journals/copies/{uuid}", a.deleteJournalCopy)
	mux.HandleFunc("GET "+peerJournals+"{uuid}", a.peerJournalState)
	mux.HandleFunc("POST "+peerJournals+"{uuid}", a.peerJournalTake)
	mux.HandleFunc("DELETE "+peerJournals+"{uuid}", a.peerJournalDrop)
	mux.HandleFunc("GET /api/v1/domains/{uuid}/journal", a.getJournal)
	mux.HandleFunc("PUT /api/v1/domains/{uuid}/journal", a.putJournal)
	mux.HandleFunc("DELETE /api/v1/domains/{uuid}/journal", a.deleteJournal)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/journal/bookmarks", a.addJournalBookmark)
	mux.HandleFunc("DELETE /api/v1/domains/{uuid}/journal/bookmarks/{id}", a.deleteJournalBookmark)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/journal/machine", a.journalMachine)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/journal/back", a.journalBack)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/journal/undo", a.journalUndo)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/journal/run", a.journalRunOn)
}

func (a *journalAPI) fail(w http.ResponseWriter, err error) {
	status := 0
	switch {
	case errors.Is(err, journal.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, journal.ErrInvalid):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, journal.ErrRefused), errors.Is(err, journal.ErrNoMoment):
		status = http.StatusConflict
	default:
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (a *journalAPI) listJournals(w http.ResponseWriter, _ *http.Request) {
	a.s.writeJSON(w, http.StatusOK, map[string]any{"journals": a.m.List()})
}

func (a *journalAPI) foreignJournals(w http.ResponseWriter, _ *http.Request) {
	l, err := a.m.Foreign()
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"journals": l})
}

// coloSupport says whether this host's QEMU could keep a machine running through a crash.
func (a *journalAPI) coloSupport(w http.ResponseWriter, r *http.Request) {
	for _, name := range []string{"qemu-system-x86_64", "/usr/libexec/qemu-kvm", "qemu-system-aarch64"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		c, err := journal.DetectCOLO(r.Context(), p)
		if err != nil {
			a.fail(w, err)
			return
		}
		a.s.writeJSON(w, http.StatusOK, c)
		return
	}
	a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "This host has no QEMU."})
}

// JournalView is a machine's protection, or what it would take.
type JournalView struct {
	Protected bool          `json:"protected"`
	Journal   *journal.Info `json:"journal,omitempty"`
	// Why it cannot be protected; empty when it can.
	Why string `json:"why,omitempty"`
	// Interval: the interval mode is possible (all disks are qcow2).
	Interval bool `json:"interval"`
	// NoMemory says why the memory cannot be kept too; empty when it can.
	NoMemory  string `json:"noMemory,omitempty"`
	Running   bool   `json:"running"`
	DiskBytes int64  `json:"diskBytes"`
	// Pools a journal can be kept in.
	Pools []string `json:"pools"`
}

func (a *journalAPI) view(uuid string) (JournalView, error) {
	v := JournalView{Pools: []string{}}
	info, err := a.m.Get(uuid)
	if err == nil {
		v.Protected, v.Journal = true, &info
	} else if !errors.Is(err, journal.ErrNotFound) {
		return v, err
	}
	x, err := a.s.backend.(journal.Host).JournalMachine(uuid)
	if err != nil {
		if v.Protected && errors.Is(err, virt.ErrNotFound) { // taken over, or the machine was deleted
			v.Why = "The machine is not on this host."
			return v, nil
		}
		return v, err
	}
	v.Why, v.Interval, v.NoMemory, v.Running = x.Why, x.Qcow2, x.NoMemory, x.Running
	for _, d := range x.Disks {
		v.DiskBytes += d.Used
	}
	pools, err := a.s.backend.(journal.Host).PoolFolders()
	for name := range pools {
		v.Pools = append(v.Pools, name)
	}
	return v, err
}

func (a *journalAPI) getJournal(w http.ResponseWriter, r *http.Request) {
	v, err := a.view(r.PathValue("uuid"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, v)
}

func (a *journalAPI) putJournal(w http.ResponseWriter, r *http.Request) {
	var b journal.Settings
	if !a.s.decode(w, r, &b) {
		return
	}
	was, _ := a.m.Get(r.PathValue("uuid"))
	if b.CopyTo != "" && (b.CopyTo != was.CopyTo || b.CopyPool != was.CopyPool) {
		if err := a.checkCopy(r.Context(), r.PathValue("uuid"), b); err != nil {
			a.fail(w, err)
			return
		}
	}
	info, err := a.m.Put(r.PathValue("uuid"), b)
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, "continuous protection of "+info.Name+" in pool "+info.Pool)
	a.s.writeJSON(w, http.StatusOK, info)
}

// deleteJournal: ?data=true deletes what was kept as well, also on the host with the copy.
func (a *journalAPI) deleteJournal(w http.ResponseWriter, r *http.Request) {
	uuid, data := r.PathValue("uuid"), r.URL.Query().Get("data") == "true"
	was, _ := a.m.Get(uuid)
	if err := a.m.Remove(uuid, data); err != nil {
		a.fail(w, err)
		return
	}
	if data && was.CopyTo != "" && a.m.Members != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := a.m.Members.DropCopy(ctx, was.CopyTo, was.UUID, was.CopyPool); err != nil && !cluster.IsStatus(err, http.StatusNotFound) {
			a.fail(w, &httpError{http.StatusBadGateway, "The journal is deleted here, but its copy on the other host is not: " + err.Error() + " Delete it there, under Backups."})
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *journalAPI) addJournalBookmark(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string    `json:"name"`
		At   time.Time `json:"at"` // empty: now
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	m, err := a.m.Bookmark(r.PathValue("uuid"), b.Name, b.At)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusCreated, m)
}

func (a *journalAPI) deleteJournalBookmark(w http.ResponseWriter, r *http.Request) {
	if err := a.m.DropBookmark(r.PathValue("uuid"), r.PathValue("id")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const sourceOff = "Confirm that the original is off and will not start again: two machines with one identity damage each other's data and network."

func (a *journalAPI) journalMachine(w http.ResponseWriter, r *http.Request) {
	var b struct {
		At time.Time `json:"at"` // empty: the newest state
		journal.NewMachine
		SourceOff bool `json:"sourceOff"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	uuid := r.PathValue("uuid")
	if err := virt.CheckName("Machine", b.Name); err != nil {
		a.fail(w, err)
		return
	}
	if b.KeepIdentity && !b.SourceOff {
		a.fail(w, &httpError{http.StatusConflict, sourceOff})
		return
	}
	at, err := a.m.Moment(uuid, b.At)
	if err != nil {
		a.fail(w, err)
		return
	}
	if b.Pool == "" { // where the journal is, disks fit too
		info, err := a.m.Get(uuid)
		if err != nil {
			a.fail(w, err)
			return
		}
		b.Pool = info.Pool
	}
	noteDetail(r, fmt.Sprintf("machine %s from %s", b.Name, at.Format(time.RFC3339)))
	job := a.s.jobs.Start("journal-machine", "Make "+b.Name+" from an earlier moment", func(ctx context.Context, report func(string)) (string, error) {
		id, notes, err := a.m.MakeMachine(ctx, uuid, at, b.NewMachine, report)
		if len(notes) > 0 {
			a.s.log.Info("machine made from a journal", "machine", b.Name, "notes", strings.Join(notes, " "))
		}
		a.s.live.Refresh()
		return id, err
	})
	a.s.writeJSON(w, http.StatusAccepted, job)
}

func (a *journalAPI) journalBack(w http.ResponseWriter, r *http.Request) {
	var b struct {
		At time.Time `json:"at"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	uuid := r.PathValue("uuid")
	info, err := a.m.Get(uuid)
	if err != nil {
		a.fail(w, err)
		return
	}
	if b.At.IsZero() {
		a.fail(w, &httpError{http.StatusUnprocessableEntity, "Pick the moment to go back to."})
		return
	}
	at, err := a.m.Moment(uuid, b.At)
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, info.Name+" back to "+at.Format(time.RFC3339))
	job := a.s.jobs.Start("journal-back", "Put "+info.Name+" back to an earlier moment", func(ctx context.Context, report func(string)) (string, error) {
		_, err := a.m.GoBack(ctx, uuid, at, report)
		a.s.live.Refresh()
		return uuid, err
	})
	a.s.writeJSON(w, http.StatusAccepted, job)
}

// journalRunOn lets the machine of a failed host go on here from its last saved memory.
func (a *journalAPI) journalRunOn(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Pool      string `json:"pool"` // for its disks; empty: where the journal is
		SourceOff bool   `json:"sourceOff"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	info, err := a.m.Get(r.PathValue("uuid"))
	if err != nil {
		a.fail(w, err)
		return
	}
	if !b.SourceOff {
		a.fail(w, &httpError{http.StatusConflict, sourceOff})
		return
	}
	if info.Timeline.Memory.IsZero() {
		a.fail(w, &httpError{http.StatusConflict, "This journal has no memory of the machine. Make the machine from it instead; it starts as after a power cut."})
		return
	}
	if b.Pool == "" {
		b.Pool = info.Pool
	}
	noteDetail(r, info.Name+" runs on from "+info.Timeline.Memory.Format(time.RFC3339))
	a.s.writeJSON(w, http.StatusAccepted, a.s.jobs.Start("journal-run", "Let "+info.Name+" run on here", func(ctx context.Context, report func(string)) (string, error) {
		notes, err := a.m.RunOn(ctx, info.UUID, b.Pool, report)
		a.s.live.Refresh()
		if len(notes) > 0 {
			return info.Name + " runs here. " + strings.Join(notes, " "), err
		}
		return info.Name + " runs here.", err
	}))
}

func (a *journalAPI) journalUndo(w http.ResponseWriter, r *http.Request) {
	if err := a.m.UndoGoBack(r.PathValue("uuid")); err != nil {
		a.fail(w, err)
		return
	}
	a.s.live.Refresh()
	w.WriteHeader(http.StatusNoContent)
}

func (a *journalAPI) takeJournal(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Pool string `json:"pool"`
		UUID string `json:"uuid"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	job := a.s.jobs.Start("journal-take", "Take over a journal", func(ctx context.Context, report func(string)) (string, error) {
		report("Looking whether the other host still writes it…")
		return b.UUID, a.m.TakeOver(ctx, b.Pool, b.UUID)
	})
	a.s.writeJSON(w, http.StatusAccepted, job)
}
