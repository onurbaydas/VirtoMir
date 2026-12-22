package api

import (
	"net/http"
	"strconv"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Limits, rights and output of the libvirt containers (#65).
type containerSetBackend interface {
	ContainerSettings(uuid string) (virt.ContainerSettings, error)
	SaveContainerSettings(uuid string, s virt.ContainerSettings) (onNextBoot bool, err error)
	ContainerLog(uuid string, tail int64) ([]byte, error)
}

func (s *Server) containerSetRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/domains/{uuid}/container", s.getContainerSet)
	mux.HandleFunc("PUT /api/v1/domains/{uuid}/container", s.saveContainerSet)
	mux.HandleFunc("GET /api/v1/domains/{uuid}/container/log", s.containerLog)
}

func (s *Server) containerSet(w http.ResponseWriter) (containerSetBackend, bool) {
	b, ok := s.backend.(containerSetBackend)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "system containers are not available"})
	}
	return b, ok
}

func (s *Server) getContainerSet(w http.ResponseWriter, r *http.Request) {
	b, ok := s.containerSet(w)
	if !ok {
		return
	}
	set, err := b.ContainerSettings(r.PathValue("uuid"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if set.App != nil && identity(r).Role < auth.Operator {
		set.App.Env = nil // often holds passwords
	}
	s.writeJSON(w, http.StatusOK, set)
}

func (s *Server) saveContainerSet(w http.ResponseWriter, r *http.Request) {
	b, ok := s.containerSet(w)
	if !ok {
		return
	}
	var set virt.ContainerSettings
	if !s.decode(w, r, &set) {
		return
	}
	uuid := r.PathValue("uuid")
	if !s.mayGrow(w, r, uuid, virt.Settings{MaxVCPUs: uint(max(set.CPUs, 0)), MemoryMiB: set.MemoryMiB}) {
		return
	}
	later, err := b.SaveContainerSettings(uuid, set)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.done(w, http.StatusOK, map[string]bool{"appliesOnNextBoot": later})
}

// containerLog is the last output of an application container (?tail= bytes, 256 KiB unless said).
func (s *Server) containerLog(w http.ResponseWriter, r *http.Request) {
	b, ok := s.containerSet(w)
	if !ok {
		return
	}
	tail, err := strconv.ParseInt(r.URL.Query().Get("tail"), 10, 64)
	if err != nil || tail <= 0 || tail > 8<<20 {
		tail = 256 << 10
	}
	out, err := b.ContainerLog(r.PathValue("uuid"), tail)
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(out)
}
