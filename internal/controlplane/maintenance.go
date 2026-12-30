package controlplane

import (
	"errors"
	"net/http"

	"github.com/owainlewis/machinist/internal/maintenance"
)

// SetMaintenanceFile configures the absolute path of a local admission marker.
// Call it before creating a Handler or serving. An empty path leaves admissions
// unchanged. The marker must live in a directory controlled by the operator.
func (s *Server) SetMaintenanceFile(path string) error {
	fence, err := maintenance.New(path)
	if err != nil {
		return err
	}
	s.maintenance = fence
	return nil
}

func (s *Server) withMaintenance(next http.Handler) http.Handler {
	if s.maintenance == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(maintenance.WithFence(r.Context(), s.maintenance)))
	})
}

func admitWork(next authenticatedHandler) authenticatedHandler {
	return func(w http.ResponseWriter, r *http.Request, tokenName string) {
		finish, admitted := maintenance.Begin(r.Context())
		if !admitted {
			writeError(w, http.StatusServiceUnavailable, maintenance.ErrFenced)
			return
		}
		defer finish()
		next(w, r, tokenName)
	}
}

func (s *Server) maintenanceStatus(w http.ResponseWriter, _ *http.Request, _ string) {
	// Never use a cached snapshot as evidence that admission is still fenced.
	w.Header().Set("Cache-Control", "no-store")
	status, err := s.maintenance.Status()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("cannot verify maintenance marker"))
		return
	}
	writeJSON(w, http.StatusOK, status)
}
