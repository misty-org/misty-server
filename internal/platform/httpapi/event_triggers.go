package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func triggerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrScheduleChanged):
		writeJSON(w, http.StatusPreconditionFailed, map[string]string{"code": "trigger_changed"})
	case errors.Is(err, db.ErrRemoteControlOff), errors.Is(err, db.ErrDeviceNotFound):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "trigger_computer_unavailable"})
	default:
		writeAutomationError(w, err)
	}
}

// A separate endpoint ensures older clients cannot unknowingly overwrite
// filters or remove the selected host. Only creation and rotation return a key.
func (s *SpacesService) PrivateTriggers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		space, id := chi.URLParam(r, "spaceID"), chi.URLParam(r, "webhookID")
		if r.Method == http.MethodGet {
			hooks, err := s.database.PrivateTriggers(r.Context(), user, space)
			if err != nil {
				triggerError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"triggers": hooks})
			return
		}
		var in db.SpaceWebhookInput
		if id != "" {
			tags := r.Header.Values("If-Match")
			if len(tags) != 1 || len(tags[0]) != 38 || !strings.HasPrefix(tags[0], "\"") || !strings.HasSuffix(tags[0], "\"") || uuid.Validate(tags[0][1:37]) != nil {
				writeJSON(w, http.StatusPreconditionFailed, map[string]string{"code": "trigger_changed"})
				return
			}
			in.IfVersion = tags[0][1:37]
		}
		if r.Method == http.MethodDelete {
			if err := s.database.DeletePrivateTrigger(r.Context(), user, space, id, in.IfVersion); err != nil {
				triggerError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if decodeJSONUpTo(w, r, &in, 64<<10) != nil {
			return
		}
		in.ID = id
		saved, err := s.database.SavePrivateTrigger(r.Context(), user, space, in)
		if err != nil {
			triggerError(w, err)
			return
		}
		status := http.StatusOK
		if id == "" {
			status = http.StatusCreated
		}
		writeJSON(w, status, saved)
	}
}
