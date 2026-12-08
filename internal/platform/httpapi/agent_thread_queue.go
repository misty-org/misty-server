package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *AgentThreadService) Queue() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		entries, err := s.database.AgentThreadQueue(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}
}

func (s *AgentThreadService) QueueEntry() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		entryID := chi.URLParam(r, "entryID")
		if r.Method == http.MethodDelete {
			if err := s.database.WithdrawAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, entryID, s.connections()); err != nil {
				writeAgentThreadError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body agentSealedBody
		if err := decodeJSONUpTo(w, r, &body, agentMessageBodyLimit); err != nil {
			return
		}
		if !body.present() {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		entry, err := s.database.EditAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, entryID, *body.Epoch, body.Sealed)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, entry)
	}
}

func (s *AgentThreadService) Claim() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			agentSealedBody
			ConnectionID string `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentMessageBodyLimit); err != nil {
			return
		}
		if !body.present() {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		sent, err := s.database.ClaimAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, chi.URLParam(r, "entryID"),
			db.AgentClaim{Epoch: *body.Epoch, Sealed: body.Sealed, ConnectionID: body.ConnectionID}, s.connections())
		s.writeSent(w, at.threadID, body.ConnectionID, sent, err)
	}
}

func (s *AgentThreadService) Read() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			Seq int64 `json:"seq"`
		}
		if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
			return
		}
		readSeq, err := s.database.MarkAgentThreadRead(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, body.Seq)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{"read_seq": readSeq})
	}
}

func (s *AgentThreadService) Pins() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		pins, err := s.database.AgentThreadPins(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"pins": pins})
	}
}

func (s *AgentThreadService) Pin() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if err := s.database.SetAgentMessagePinned(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			chi.URLParam(r, "messageID"), r.Method == http.MethodPut); err != nil {
			writeAgentThreadError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
