package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) SpaceOrchestrator() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodGet {
			item, err := s.database.GetOrInitSpaceOrchestrator(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"space_id":            item.SpaceID,
				"conversation_id":     item.ConversationID,
				"agent_id":            item.AgentID,
				"name":                item.Name,
				"instructions":        item.Instructions,
				"context_text":        item.ContextText,
				"voice_id":            item.VoiceID,
				"voice_key_saved":     item.VoiceKeySaved,
				"voice_turns_per_day": item.VoiceTurns,
				"appearance":          item.Appearance,
				"skills":              item.Skills,
				"enabled":             item.Enabled,
				"can_edit":            item.CanEdit,
				"created_at":          item.CreatedAt,
				"updated_at":          item.UpdatedAt,
			})
			return
		}
		if r.Method != http.MethodPatch {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var patch db.SpaceOrchestratorPatch
		if decodeJSON(w, r, &patch) != nil {
			return
		}
		item, err := s.database.UpdateSpaceOrchestrator(r.Context(), userID, spaceID, patch)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}
