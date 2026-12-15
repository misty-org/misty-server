package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *AgentThreadService) MentionAgent() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var in db.MentionAgentInput
		if err := decodeJSONUpTo(w, r, &in, agentThreadBodyLimit); err != nil {
			return
		}
		out, err := s.database.MentionAgent(r.Context(), at.userID, at.spaceID, at.conversationID, chi.URLParam(r, "messageID"), in, s.connections())
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, out)
	}
}

func (s *AgentThreadService) AgentDestinations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		out, err := s.database.AgentDestinations(r.Context(), at.userID, at.spaceID, at.conversationID, r.URL.Query().Get("source_thread_id"))
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"destinations": out})
	}
}

func (s *AgentThreadService) HandoffAgent() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var in db.AgentHandoffInput
		if err := decodeJSONUpTo(w, r, &in, agentThreadBodyLimit); err != nil {
			return
		}
		out, err := s.database.HandoffAgent(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, in, s.connections())
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if out.AgentSent != nil {
			s.writeSent(w, at.threadID, "", *out.AgentSent, nil)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}
