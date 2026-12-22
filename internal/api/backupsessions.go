package api

// The backup API (#79): third-party backup software reads a machine's disks at one moment,
// only what changed since its last visit if it likes, and writes them back as a new machine.
// docs/backup-api.md is the description for those who build against it.

import (
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// BackupSessioner is the part of the backend backup software talks to.
type BackupSessioner interface {
	StartBackupSession(uuid, client, from string) (virt.BackupSession, error)
	BackupSessions(uuid string) []virt.BackupSession
	BackupSessionOf(uuid, id string) (virt.BackupSession, error)
	EndBackupSession(uuid, id string, ok bool) error
	SessionExtents(uuid, id, target string, offset int64) ([]virt.SessionExtent, int64, error)
	SessionDisk(uuid, id, target string) (io.ReadSeekCloser, error)
	Checkpoints(uuid string) ([]virt.Checkpoint, error)
	DeleteCheckpoint(uuid, name string) error
	StartRestoreSession(client string, o virt.RestoreSpec) (virt.BackupSession, error)
	RestoreSessions() []virt.BackupSession
	RestoreSession(id string) (virt.BackupSession, error)
	WriteRestoreDisk(id, target string, offset, length int64, r io.Reader) (int64, error)
	ZeroRestoreDisk(id, target string, offset, length int64) error
	EndRestoreSession(id string, finish bool) (virt.ArchiveResult, error)
}

func (s *Server) backupSessionRoutes(mux *routeMux) {
	handle := func(pattern string, h func(w http.ResponseWriter, r *http.Request, b BackupSessioner)) {
		mux.named(pattern, handlerName(h), func(w http.ResponseWriter, r *http.Request) {
			b, ok := s.backend.(BackupSessioner)
			if !s.absent(w, !ok, "backup sessions") {
				h(w, r, b)
			}
		})
	}
	handle("GET /api/v1/backup-sessions", s.listBackupSessions)
	handle("GET /api/v1/domains/{uuid}/backup-sessions", s.listMachineBackupSessions)
	handle("POST /api/v1/domains/{uuid}/backup-sessions", s.startBackupSession)
	handle("GET /api/v1/domains/{uuid}/backup-sessions/{id}", s.getBackupSession)
	handle("DELETE /api/v1/domains/{uuid}/backup-sessions/{id}", s.endBackupSession)
	handle("GET /api/v1/domains/{uuid}/backup-sessions/{id}/disks/{target}/extents", s.sessionExtents)
	handle("GET /api/v1/domains/{uuid}/backup-sessions/{id}/disks/{target}/data", s.sessionData)
	handle("GET /api/v1/domains/{uuid}/checkpoints", s.listCheckpoints)
	handle("DELETE /api/v1/domains/{uuid}/checkpoints/{name}", s.deleteCheckpoint)
	handle("GET /api/v1/restore-sessions", s.listRestoreSessions)
	handle("POST /api/v1/restore-sessions", s.startRestoreSession)
	handle("GET /api/v1/restore-sessions/{id}", s.getRestoreSession)
	handle("PUT /api/v1/restore-sessions/{id}/disks/{target}/data", s.writeRestoreDisk)
	handle("POST /api/v1/restore-sessions/{id}/disks/{target}/zero", s.zeroRestoreDisk)
	handle("POST /api/v1/restore-sessions/{id}/finish", s.finishRestoreSession)
	handle("DELETE /api/v1/restore-sessions/{id}", s.dropRestoreSession)
}

// backupClient names who keeps checkpoints: the token of the product, or the user.
func backupClient(id auth.Identity) string {
	if id.Token != "" {
		return id.Token
	}
	if id.Name == "" {
		return "local" // sign-in is off
	}
	return id.Name
}

func (s *Server) listBackupSessions(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	s.writeJSON(w, http.StatusOK, map[string]any{"sessions": b.BackupSessions(r.PathValue("uuid"))})
}

func (s *Server) startBackupSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	var body struct {
		From string `json:"from"`
	}
	if r.ContentLength != 0 && !s.decode(w, r, &body) {
		return
	}
	v, err := b.StartBackupSession(r.PathValue("uuid"), backupClient(identity(r)), body.From)
	if err != nil {
		s.writeError(w, err)
		return
	}
	noteDetail(r, "backup session of "+v.Machine+" for "+v.Client)
	s.writeJSON(w, http.StatusCreated, v)
}

func (s *Server) getBackupSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	v, err := b.BackupSessionOf(r.PathValue("uuid"), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// endBackupSession: ?result=failed keeps the older checkpoint as the base of the next session.
func (s *Server) endBackupSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	result := r.URL.Query().Get("result")
	if result != "" && result != "ok" && result != "failed" {
		s.writeError(w, &virt.InvalidError{Message: "result is ok or failed."})
		return
	}
	if err := b.EndBackupSession(r.PathValue("uuid"), r.PathValue("id"), result != "failed"); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) sessionExtents(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	var offset int64
	if q := r.URL.Query().Get("offset"); q != "" {
		var err error
		if offset, err = strconv.ParseInt(q, 10, 64); err != nil {
			s.writeError(w, &virt.InvalidError{Message: "offset is a number of bytes."})
			return
		}
	}
	list, next, err := b.SessionExtents(r.PathValue("uuid"), r.PathValue("id"), r.PathValue("target"), offset)
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := map[string]any{"extents": list}
	if next >= 0 {
		out["next"] = next
	}
	s.writeJSON(w, http.StatusOK, out)
}

// sessionData serves a disk like a file, with Range requests.
func (s *Server) sessionData(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	f, err := b.SessionDisk(r.PathValue("uuid"), r.PathValue("id"), r.PathValue("target"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment")
	h.Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", time.Time{}, f)
}

func (s *Server) listCheckpoints(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	list, err := b.Checkpoints(r.PathValue("uuid"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"checkpoints": list})
}

func (s *Server) deleteCheckpoint(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	if err := b.DeleteCheckpoint(r.PathValue("uuid"), r.PathValue("name")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listRestoreSessions(w http.ResponseWriter, _ *http.Request, b BackupSessioner) {
	s.writeJSON(w, http.StatusOK, map[string]any{"sessions": b.RestoreSessions()})
}

func (s *Server) startRestoreSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	var o virt.RestoreSpec
	if !s.decode(w, r, &o) {
		return
	}
	v, err := b.StartRestoreSession(backupClient(identity(r)), o)
	if err != nil {
		s.writeError(w, err)
		return
	}
	noteDetail(r, "restore of "+v.Machine+" by "+v.Client)
	s.writeJSON(w, http.StatusCreated, v)
}

func (s *Server) getRestoreSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	v, err := b.RestoreSession(r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

var contentRangeRE = regexp.MustCompile(`^bytes (\d{1,18})-(\d{1,18})/(\*|\d{1,18})$`)

// writeRestoreDisk: where the body goes is said by Content-Range or ?offset=.
func (s *Server) writeRestoreDisk(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	var offset int64
	length := r.ContentLength
	bad := false
	if h := r.Header.Get("Content-Range"); h != "" {
		m := contentRangeRE.FindStringSubmatch(h)
		if bad = m == nil; !bad {
			first, _ := strconv.ParseInt(m[1], 10, 64)
			last, _ := strconv.ParseInt(m[2], 10, 64)
			bad = last < first || length >= 0 && length != last-first+1
			offset, length = first, last-first+1
		}
	} else if q := r.URL.Query().Get("offset"); q != "" {
		var err error
		offset, err = strconv.ParseInt(q, 10, 64)
		bad = err != nil
	}
	if bad {
		s.writeError(w, &virt.InvalidError{Message: "Say where the data goes: Content-Range: bytes 0-65535/*, or ?offset=0."})
		return
	}
	n, err := b.WriteRestoreDisk(r.PathValue("id"), r.PathValue("target"), offset, length, r.Body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]int64{"writtenBytes": n})
}

func (s *Server) zeroRestoreDisk(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	var e virt.SessionExtent
	if !s.decode(w, r, &e) {
		return
	}
	if err := b.ZeroRestoreDisk(r.PathValue("id"), r.PathValue("target"), e.Offset, e.Length); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) finishRestoreSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	res, err := b.EndRestoreSession(r.PathValue("id"), true)
	if err != nil {
		s.writeError(w, err)
		return
	}
	noteDetail(r, "machine "+res.Name+" restored")
	s.recordOwner(r, res.UUID)
	s.done(w, http.StatusCreated, res)
}

func (s *Server) dropRestoreSession(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	if _, err := b.EndRestoreSession(r.PathValue("id"), false); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listMachineBackupSessions is listBackupSessions for the machine in the path.
func (s *Server) listMachineBackupSessions(w http.ResponseWriter, r *http.Request, b BackupSessioner) {
	s.listBackupSessions(w, r, b)
}
