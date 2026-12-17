package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	agentTurnStateWindow = 5 * time.Second
	agentTurnStateBurst  = 12
)

func (s *AgentThreadService) SpaceThreads() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		limit, err := strconv.Atoi(defaultZero(r.URL.Query().Get("limit")))
		if err != nil || limit < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		var archived *bool
		if raw, found := r.URL.Query()["archived"]; found {
			if len(raw) != 1 || (raw[0] != "true" && raw[0] != "false") {
				writeAgentThreadError(w, db.ErrSpaceInvalid)
				return
			}
			filter := raw[0] == "true"
			archived = &filter
		}
		page, err := s.database.SpaceAgentThreadsByArchive(r.Context(), at.userID, at.spaceID, r.URL.Query().Get("before"), limit, archived)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}

func (s *AgentThreadService) Pinned() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		pinned := r.Method == http.MethodPut
		var body struct {
			Order *string `json:"order"`
		}
		if pinned {
			if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
				return
			}
		}
		pin, err := s.database.SetAgentThreadPinned(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, pinned, body.Order)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, pin)
	}
}

type agentTurnStateFrame struct {
	ThreadID  string `json:"thread_id"`
	TurnNonce string `json:"turn_nonce"`
	State     string `json:"state"`
	Waiting   *bool  `json:"waiting"`
}

func parseAgentTurnState(payload []byte) (agentTurnStateFrame, bool) {
	var frame agentTurnStateFrame
	if json.Unmarshal(payload, &frame) != nil || frame.ThreadID == "" || len(frame.ThreadID) > 128 || len(frame.TurnNonce) > 128 {
		return frame, false
	}
	if frame.State == "" && frame.Waiting != nil {
		frame.State = db.AgentRunWorking
		if *frame.Waiting {
			frame.State = db.AgentRunApproval
		}
	}
	return frame, db.ValidAgentRunState(frame.State)
}

func (s *RealtimeService) allowTurnState(client *RealtimeClient, now time.Time) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if now.Sub(client.turnStateAt) >= agentTurnStateWindow {
		client.turnStateAt, client.turnStateCount = now, 0
	}
	if client.turnStateCount >= agentTurnStateBurst {
		return false
	}
	client.turnStateCount++
	return true
}

func (s *RealtimeService) setAgentTurnState(client *RealtimeClient, payload []byte) {
	frame, ok := parseAgentTurnState(payload)
	if !ok || s.database == nil {
		return
	}
	s.Mu.RLock()
	holds := client.agentLeases[frame.ThreadID]
	s.Mu.RUnlock()
	if !holds || !s.allowTurnState(client, time.Now()) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.database.SetAgentRunState(ctx, client.UserID, client.ConnectionID, frame.ThreadID, frame.State)
}
