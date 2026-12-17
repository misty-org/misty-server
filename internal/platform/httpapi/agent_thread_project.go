package api

import (
	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"net/http"
)

func (s *AgentThreadService) PromoteThread() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		device, ok := sessionDevice(w, r, s.database, at.userID)
		if !ok {
			return
		}
		var body db.ThreadProjectInput
		if decodeJSONUpTo(w, r, &body, 2048) != nil {
			return
		}
		project, err := s.database.PromoteThread(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, currentSessionHash(r), device, body)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"project_id": project.ID, "thread_id": at.threadID, "space_id": at.spaceID})
	}
}

func (s *AgentThreadService) PromoteThreads() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		device, ok := sessionDevice(w, r, s.database, userID)
		if !ok {
			return
		}
		var body db.ThreadGroupProjectInput
		if decodeJSONUpTo(w, r, &body, 8192) != nil {
			return
		}
		project, err := s.database.PromoteThreads(r.Context(), userID, spaceID, currentSessionHash(r), device, body)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		ids := make([]string, 0, len(body.Threads))
		for _, item := range body.Threads {
			ids = append(ids, item.ThreadID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"project_id": project.ID, "space_id": spaceID, "thread_ids": ids})
	}
}
