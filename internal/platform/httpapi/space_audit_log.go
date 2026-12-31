package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) AuditLog() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		q := r.URL.Query()
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		entries, err := s.database.SpaceAuditLog(r.Context(), userID, chi.URLParam(r, "spaceID"), db.AuditLogQuery{
			ActorUserID: strings.TrimSpace(q.Get("actor_user_id")),
			Category:    strings.TrimSpace(q.Get("category")),
			Action:      strings.TrimSpace(q.Get("action")),
			Before:      before,
			Limit:       limit,
		})
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}
}
