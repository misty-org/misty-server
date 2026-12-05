package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxAgentMemoryBodyBytes = db.MaxAgentMemoryBytes*6 + 1024

func agentMemoryScope(r *http.Request) db.AgentMemoryScope {
	return db.AgentMemoryScope{
		SpaceID:        chi.URLParam(r, "spaceID"),
		AgentID:        chi.URLParam(r, "agentID"),
		ConversationID: r.URL.Query().Get("conversation"),
	}
}

func (s *SpaceArtifactService) AgentMemory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		files, err := s.database.AgentMemory(r.Context(), userID, agentMemoryScope(r))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
	}
}

func (s *SpaceArtifactService) PutAgentMemory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		var body struct {
			Content     *string `json:"content"`
			BaseVersion int64   `json:"base_version"`
		}
		if decodeJSONUpTo(w, r, &body, maxAgentMemoryBodyBytes) != nil {
			return
		}
		if body.Content == nil {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		file, err := s.database.PutAgentMemory(r.Context(), userID, agentMemoryScope(r), r.URL.Query().Get("person"),
			chi.URLParam(r, "name"), *body.Content, body.BaseVersion)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, file)
	}
}

func (s *SpaceArtifactService) DeleteAgentMemory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		if err := s.database.DeleteAgentMemory(r.Context(), userID, agentMemoryScope(r), r.URL.Query().Get("person"),
			chi.URLParam(r, "name")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
