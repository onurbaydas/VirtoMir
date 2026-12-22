package api

import (
	"net/http"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// ThinPooler is the part of the backend that knows LVM thin pools (#11).
type ThinPooler interface {
	ThinPools(pool string) ([]virt.ThinPool, error)
	SetThinPool(pool string, spec virt.ThinPoolSpec) error
}

func (s *Server) thinPooler(w http.ResponseWriter) (ThinPooler, bool) {
	t, ok := s.backend.(ThinPooler)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "thin pools are not available"})
	}
	return t, ok
}

func (s *Server) listThin(w http.ResponseWriter, r *http.Request) {
	if t, ok := s.thinPooler(w); ok {
		list, err := t.ThinPools(r.PathValue("pool"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"thinPools": list})
	}
}

func (s *Server) setThin(w http.ResponseWriter, r *http.Request) {
	t, ok := s.thinPooler(w)
	if !ok {
		return
	}
	var spec virt.ThinPoolSpec
	if !s.decode(w, r, &spec) {
		return
	}
	if err := t.SetThinPool(r.PathValue("pool"), spec); err != nil {
		s.writeError(w, err)
		return
	}
	s.live.Refresh()
	w.WriteHeader(http.StatusNoContent)
}
