package api

import "net/http"

func (s *AgentThreadService) Comments() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			Text        string `json:"text"`
			ClientNonce string `json:"client_nonce"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentMessageBodyLimit); err != nil {
			return
		}
		saved, err := s.database.PostAgentThreadComment(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, body.ClientNonce, body.Text)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, saved)
	}
}
