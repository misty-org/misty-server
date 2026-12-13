package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const channelMemoryBodyLimit = 512 << 10

func (s *AgentThreadService) ChannelMemory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		channelID := strings.TrimSpace(chi.URLParam(r, "conversationID"))
		if spaceID == "" || channelID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}

		switch r.Method {
		case http.MethodGet:
			files, err := s.database.ListChannelMemory(r.Context(), userID, spaceID, channelID)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"files": files})

		case http.MethodPut:
			var body struct {
				OwnerHandle     string `json:"owner_handle"`
				Name            string `json:"name"`
				Content         string `json:"content"`
				AgentName       string `json:"agent_name"`
				ExpectedVersion *int64 `json:"expected_version"`
			}
			if err := decodeJSONUpTo(w, r, &body, channelMemoryBodyLimit); err != nil {
				return
			}
			memberName := "Member"
			if member, err := s.database.CollabMember(r.Context(), spaceID, userID); err == nil && strings.TrimSpace(member.Name) != "" {
				memberName = member.Name
			}
			saved, err := s.database.PutChannelMemory(r.Context(), db.PutChannelMemoryInput{
				SpaceID:         spaceID,
				ChannelID:       channelID,
				OwnerHandle:     body.OwnerHandle,
				Name:            body.Name,
				Content:         body.Content,
				UserID:          userID,
				UserName:        memberName,
				AgentName:       strings.TrimSpace(body.AgentName),
				ExpectedVersion: body.ExpectedVersion,
			})
			if err != nil {
				if errors.Is(err, db.ErrMemoryInvalid) {
					writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_memory_file"})
					return
				}
				if errors.Is(err, db.ErrMemoryConflict) {
					writeJSON(w, http.StatusConflict, map[string]string{"code": "version_conflict"})
					return
				}
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"file": saved})

		case http.MethodDelete:
			owner := r.URL.Query().Get("owner")
			name := r.URL.Query().Get("name")
			if err := s.database.DeleteChannelMemory(r.Context(), userID, spaceID, channelID, owner, name); err != nil {
				if errors.Is(err, db.ErrMemoryInvalid) {
					writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_memory_file"})
					return
				}
				if errors.Is(err, db.ErrMemoryNotFound) {
					writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
					return
				}
				writeAgentThreadError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
