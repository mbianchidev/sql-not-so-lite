package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/synctune-open/sql-not-so-lite/internal/update"
)

// UpdateController is the part of the updater that the API exposes.
type UpdateController interface {
	Status() update.Status
	Do(update.Action) error
}

// SetUpdates connects the updater behind /api/update.
func (s *HTTPServer) SetUpdates(updates UpdateController) { s.updates = updates }

var sameOrigin = http.NewCrossOriginProtection()

func (s *HTTPServer) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if s.updates == nil {
		writeError(w, http.StatusServiceUnavailable, "updates are unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.updates.Status())
	case http.MethodPost:
		// Local workspaces often run without a token, so other websites must
		// not be able to postpone or start updates.
		if err := sameOrigin.Check(r); err != nil {
			writeError(w, http.StatusForbidden, "update actions are only accepted from this workspace")
			return
		}
		var req struct {
			Action update.Action `json:"action"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		switch err := s.updates.Do(req.Action); {
		case errors.Is(err, update.ErrUnknownAction):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, update.ErrNotAllowed):
			writeError(w, http.StatusConflict, err.Error())
		case err != nil:
			writeError(w, http.StatusInternalServerError, err.Error())
		default:
			writeJSON(w, http.StatusAccepted, s.updates.Status())
		}
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
