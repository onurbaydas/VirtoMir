package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// GuestAgent talks to the guest agent inside a running machine.
type GuestAgent interface {
	GuestInfo(uuid string) (virt.GuestInfo, error)
	SetGuestPassword(uuid, user, password string) error
}

func (s *Server) guestAgent(w http.ResponseWriter) (GuestAgent, bool) {
	g, ok := s.backend.(GuestAgent)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "the guest agent is not available"})
	}
	return g, ok
}

// getGuestInfo is separate from the machine page so a slow agent never delays the page.
func (s *Server) getGuestInfo(w http.ResponseWriter, r *http.Request) {
	g, ok := s.guestAgent(w)
	if !ok {
		return
	}
	info, err := g.GuestInfo(r.PathValue("uuid"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, info)
}

// setGuestPassword: the password is never logged (the activity log keeps no request bodies).
func (s *Server) setGuestPassword(w http.ResponseWriter, r *http.Request) {
	g, ok := s.guestAgent(w)
	if !ok {
		return
	}
	var body struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	if err := g.SetGuestPassword(r.PathValue("uuid"), body.User, body.Password); err != nil {
		s.writeError(w, err)
		return
	}
	s.done(w, http.StatusNoContent, nil)
}

// GuestExecer runs a program inside a running machine through its guest agent.
type GuestExecer interface {
	GuestExec(ctx context.Context, uuid string, argv []string) (virt.GuestExecResult, error)
}

// guestExec is for admins only (the default for writes): it runs anything as root inside the
// machine. It waits at most 25 seconds, under the 30 seconds of a call between members;
// longer work is started detached (systemd-run) and followed with further calls.
func (s *Server) guestExec(w http.ResponseWriter, r *http.Request) {
	g, ok := s.backend.(GuestExecer)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "running programs in machines is not available"})
		return
	}
	var body struct {
		Argv []string `json:"argv"`
	}
	if !s.decode(w, r, &body) || !s.guestAllowed(w) {
		return
	}
	if memberWork(r) && len(body.Argv) > 0 {
		noteDetail(r, body.Argv[0]) // the setup of a Kubernetes node: its script holds join tokens
	} else {
		noteDetail(r, commandLine(body.Argv))
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	res, err := g.GuestExec(ctx, r.PathValue("uuid"), body.Argv)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "the program did not end within 25 seconds; it keeps running inside the machine"})
			return
		}
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// memberWork reports whether another member calls for its own work (setting up a Kubernetes
// node), not to pass on what a user asked for.
func memberWork(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), cluster.AuthScheme) && r.Header.Get(cluster.HeaderVia) == ""
}

// commandLine shows argv the way it would be typed.
func commandLine(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t\n\"'\\") {
			a = strconv.Quote(a)
		}
		out[i] = a
	}
	return strings.Join(out, " ")
}

// guestAllowed: the host's owner can turn programs and files in machines off for everybody,
// VirtoMir's own admins included (-guest-exec=false).
func (s *Server) guestAllowed(w http.ResponseWriter) bool {
	if s.guestExecOff {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "Running programs and copying files in machines is turned off on this host (-guest-exec=false)."})
		return false
	}
	return true
}

// GuestFiler copies files in and out of a running machine through its guest agent.
type GuestFiler interface {
	GuestReadFile(ctx context.Context, uuid, path string, w io.Writer) error
	GuestWriteFile(ctx context.Context, uuid, path string, r io.Reader, overwrite bool) error
}

func (s *Server) guestFiler(w http.ResponseWriter) (GuestFiler, bool) {
	g, ok := s.backend.(GuestFiler)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "copying files in machines is not available"})
		return nil, false
	}
	return g, s.guestAllowed(w)
}

// guestDownload sends one file of the machine (admins only, see requiredRole). It is a read,
// but one of any file as root, so it is recorded like a change.
func (s *Server) guestDownload(w http.ResponseWriter, r *http.Request) {
	g, ok := s.guestFiler(w)
	if !ok {
		return
	}
	file := r.URL.Query().Get("path")
	name := file[strings.LastIndexAny(file, `/\`)+1:]
	out := &lateWriter{w: w, name: name}
	err := g.GuestReadFile(r.Context(), r.PathValue("uuid"), file, out)
	id := identity(r)
	entry := activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: r.URL.Path, Status: http.StatusOK, Detail: file}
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
		out.start() // an empty file
	}
}

// lateWriter sends the headers of a download with its first bytes, so an error before them
// is still an error answer.
type lateWriter struct {
	w       http.ResponseWriter
	name    string
	started bool
}

func (l *lateWriter) start() {
	if !l.started {
		l.started = true
		l.w.Header().Set("Content-Type", "application/octet-stream")
		l.w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": l.name}))
		l.w.Header().Set("X-Content-Type-Options", "nosniff")
		l.w.WriteHeader(http.StatusOK)
	}
}

func (l *lateWriter) Write(p []byte) (int, error) {
	l.start()
	return l.w.Write(p)
}

// guestUpload writes the request body to a file in the machine; ?overwrite=true replaces one
// that is there.
func (s *Server) guestUpload(w http.ResponseWriter, r *http.Request) {
	g, ok := s.guestFiler(w)
	if !ok {
		return
	}
	file := r.URL.Query().Get("path")
	noteDetail(r, file)
	if r.ContentLength > virt.MaxGuestFile {
		s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": fmt.Sprintf("Files up to %d MiB go through the guest agent; copy larger ones over the network.", virt.MaxGuestFile>>20)})
		return
	}
	err := g.GuestWriteFile(r.Context(), r.PathValue("uuid"), file, http.MaxBytesReader(w, r.Body, virt.MaxGuestFile), r.URL.Query().Get("overwrite") == "true")
	if errors.Is(err, virt.ErrGuestFileExists) {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": file + " is already in the machine.", "code": "exists"})
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.done(w, http.StatusNoContent, nil)
}
