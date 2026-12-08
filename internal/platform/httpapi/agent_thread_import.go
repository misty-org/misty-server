package api

import (
	"net/http"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type agentImportItemBody struct {
	agentSealedBody
	Kind        string     `json:"kind"`
	ClientNonce string     `json:"client_nonce"`
	TurnNonce   string     `json:"turn_nonce"`
	CreatedAt   *time.Time `json:"created_at"`
}

func (b agentImportItemBody) item() (db.AgentImportItem, bool) {
	if !b.present() || b.CreatedAt == nil {
		return db.AgentImportItem{}, false
	}
	nonce := b.ClientNonce
	switch b.Kind {
	case "person":
		if b.TurnNonce != "" {
			return db.AgentImportItem{}, false
		}
	case "agent":
		if b.ClientNonce != "" {
			return db.AgentImportItem{}, false
		}
		nonce = b.TurnNonce
	default:
		return db.AgentImportItem{}, false
	}
	return db.AgentImportItem{Kind: b.Kind, Nonce: nonce, Epoch: *b.Epoch, Sealed: b.Sealed, CreatedAt: *b.CreatedAt}, true
}

func (s *AgentThreadService) Import() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			Items        []agentImportItemBody `json:"items"`
			ConnectionID string                `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentImportBodyLimit); err != nil {
			return
		}
		if len(body.Items) == 0 || len(body.Items) > db.MaxAgentImportItems {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		items := make([]db.AgentImportItem, 0, len(body.Items))
		for _, raw := range body.Items {
			item, ok := raw.item()
			if !ok {
				writeAgentThreadError(w, db.ErrSpaceInvalid)
				return
			}
			items = append(items, item)
		}
		imported, err := s.database.ImportAgentThreadMessages(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			items, body.ConnectionID, s.connections())
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if imported.Lease {
			s.realtime.holdAgentLease(body.ConnectionID, at.threadID)
		}
		writeJSON(w, http.StatusOK, imported)
	}
}

func (s *AgentThreadService) ImportLease() http.HandlerFunc {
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
		if err := s.database.TakeAgentImportLease(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			body.ConnectionID, s.connections()); err != nil {
			writeAgentThreadError(w, err)
			return
		}
		s.realtime.holdAgentLease(body.ConnectionID, at.threadID)
		writeJSON(w, http.StatusOK, map[string]bool{"lease": true})
	}
}

func (s *AgentThreadService) ImportDone() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		thread, released, err := s.database.FinishAgentThreadImport(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if released != "" {
			s.realtime.dropAgentLease(released, at.threadID)
		}
		s.realtime.forgetThreadReaders(at.threadID)
		writeJSON(w, http.StatusOK, thread)
	}
}
