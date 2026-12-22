package api

// Machines from Proxmox VE, XCP-ng and XenServer, Hyper-V and the others of internal/imports
// (ADR-0085). Admins only: the default of requiredRole for a POST.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

func (s *Server) platformImportRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/imports/inventory", s.importInventory)
	mux.HandleFunc("POST /api/v1/imports/machines", s.importMachine)
}

func (s *Server) importsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, imports.ErrInvalid):
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	case errors.Is(err, imports.ErrSource):
		s.writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	default:
		s.writeError(w, err)
	}
}

// importInventory lists what a source has. It is a POST because the password is in its body.
// A certificate nobody vouches for is answered with its fingerprint, for a person to compare.
func (s *Server) importInventory(w http.ResponseWriter, r *http.Request) {
	var c imports.Connection
	if !s.decode(w, r, &c) {
		return
	}
	if err := s.withCloud(&c); err != nil {
		s.writeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	ms, err := imports.List(ctx, c)
	var cert *imports.UntrustedCert
	if errors.As(err, &cert) {
		s.writeJSON(w, http.StatusOK, map[string]any{"machines": []imports.Machine{}, "fingerprint": cert.Fingerprint})
		return
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "the source did not answer within 90 seconds"})
			return
		}
		s.importsError(w, err)
		return
	}
	if ms == nil {
		ms = []imports.Machine{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"machines": ms})
}

// importMachine copies one machine in the background; two at a time, the others wait.
func (s *Server) importMachine(w http.ResponseWriter, r *http.Request) {
	to, ok := s.backend.(imports.Target)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "importing machines is not available"})
		return
	}
	var req imports.Request
	if !s.decode(w, r, &req) {
		return
	}
	if err := req.Check(); err != nil {
		s.importsError(w, err)
		return
	}
	if err := s.withCloud(&req.Connection); err != nil {
		s.writeError(w, err)
		return
	}
	job := s.jobs.Start("import", "Import "+req.Name, func(ctx context.Context, report func(string)) (string, error) {
		report("Waiting for the copies before it…")
		select {
		case s.importSlots <- struct{}{}:
			defer func() { <-s.importSlots }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
		done := s.useBundle(ctx, req.Connection)
		uuid, err := imports.Import(ctx, to, req, report)
		done(err == nil)
		if err == nil {
			s.recordOwner(r, uuid)
			s.live.Refresh()
		}
		return uuid, err
	})
	s.writeJSON(w, http.StatusAccepted, job)
}
