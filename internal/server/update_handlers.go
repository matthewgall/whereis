package server

import (
	"errors"
	"net/http"

	"whereis.gall.family/internal/update"
)

// handleAPIUpdateStatus serves GET /api/admin/update/status.
// It checks GitHub for a newer release and reports whether this platform
// supports self-update.
func (s *Server) handleAPIUpdateStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.update.Status(r.Context())
	if err != nil {
		s.jsonError(w, err, http.StatusBadGateway)
		return
	}
	s.json(w, st)
}

// handleAPIUpdateApply serves POST /api/admin/update/apply.
// It verifies checksums before swapping the binary and never restarts the
// process; the response tells the caller a restart is required.
func (s *Server) handleAPIUpdateApply(w http.ResponseWriter, r *http.Request) {
	res, err := s.update.Apply(r.Context())
	switch {
	case errors.Is(err, update.ErrUpToDate):
		s.jsonError(w, err, http.StatusConflict)
		return
	case errors.Is(err, update.ErrUnknownVersion):
		s.jsonError(w, err, http.StatusBadRequest)
		return
	case err != nil:
		s.logger.Error("self-update failed", "error", err)
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.logger.Info("self-update applied", "from", res.From, "to", res.To, "backup", res.BackupPath)
	s.json(w, res)
}
