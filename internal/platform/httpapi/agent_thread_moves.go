package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *AgentThreadService) Lease() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			ConnectionID string `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
			return
		}
		if err := s.database.TakeAgentMoveLease(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			body.ConnectionID, s.connections()); err != nil {
			writeAgentThreadError(w, err)
			return
		}
		s.realtime.holdAgentLease(body.ConnectionID, at.threadID)
		writeJSON(w, http.StatusOK, map[string]bool{"lease": true})
	}
}

func (s *AgentThreadService) Moves() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			ClientNonce   string `json:"client_nonce"`
			ToTurnNonce   string `json:"to_turn_nonce"`
			FolderVersion int64  `json:"folder_version"`
			ConnectionID  string `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, 2048); err != nil {
			return
		}
		message, err := s.database.RecordAgentMove(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, db.AgentMove{
			ClientNonce: body.ClientNonce, ToTurnNonce: body.ToTurnNonce, FolderVersion: body.FolderVersion, ConnectionID: body.ConnectionID})
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": message})
	}
}
