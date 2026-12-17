package api

import (
	"encoding/json"
	"errors"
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
		var body struct {
			agentBody
			db.AgentQueueEdit
			Order   *db.AgentQueueOrder `json:"order"`
			Target  json.RawMessage     `json:"target_device_id"`
			Refused string              `json:"refused"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentMessageBodyLimit); err != nil {
			return
		}
		if body.AgentQueueEdit != (db.AgentQueueEdit{}) && len(body.Body) == 0 {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		if body.Order != nil {
			if len(body.Body) != 0 || len(body.Target) != 0 || body.Refused != "" {
				writeAgentThreadError(w, db.ErrSpaceInvalid)
				return
			}
			if err := s.database.ReorderAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, entryID, *body.Order); err != nil {
				writeAgentThreadError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		entry, err := s.changeQueueEntry(w, r, at, entryID, body.Body, body.Target, body.Refused, body.AgentQueueEdit)
		if err == errQueueAnswered {
			return
		}
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, entry)
	}
}

var errQueueAnswered = errors.New("the request was already answered")

func (s *AgentThreadService) changeQueueEntry(w http.ResponseWriter, r *http.Request, at agentThreadPlace, entryID string,
	body, target json.RawMessage, refused string, edit db.AgentQueueEdit) (*db.AgentQueueEntry, error) {
	kinds := 0
	for _, given := range []bool{len(body) > 0, len(target) > 0, refused != ""} {
		if given {
			kinds++
		}
	}
	if kinds != 1 {
		return nil, db.ErrSpaceInvalid
	}
	if len(body) > 0 {
		return s.database.EditAgentQueueEntryWithHold(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, entryID, body, edit)
	}
	device, ok := sessionDevice(w, r, s.database, at.userID)
	if !ok {
		return nil, errQueueAnswered
	}
	if refused != "" {
		return s.database.RefuseAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, entryID, device, refused)
	}
	picked := ""
	if string(target) != "null" {
		if err := json.Unmarshal(target, &picked); err != nil {
			return nil, db.ErrSpaceInvalid
		}
		if picked == "" {
			return nil, db.ErrSpaceInvalid
		}
	}
	return s.database.RetargetAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, entryID,
		device, picked, s.connections())
}

func (s *AgentThreadService) QueueEditHold() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			db.AgentQueueEdit
			Action string `json:"action"`
		}
		if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
			return
		}
		status, err := s.database.AgentQueueEditHold(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, chi.URLParam(r, "entryID"), body.Action, body.AgentQueueEdit)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": status})
	}
}

func (s *AgentThreadService) Claim() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			agentBody
			ConnectionID      string `json:"connection_id"`
			WorkflowTimeouts  bool   `json:"workflow_timeouts"`
			EnvironmentSchema int    `json:"environment_schema"`
			ExpectedRevision  string `json:"expected_revision"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentMessageBodyLimit); err != nil {
			return
		}
		var device string
		if body.EnvironmentSchema != 0 {
			if device, ok = sessionDevice(w, r, s.database, at.userID); !ok {
				return
			}
		}
		sent, err := s.database.ClaimAgentQueueEntry(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, chi.URLParam(r, "entryID"),
			db.AgentClaim{ExpectedRevision: body.ExpectedRevision, EnvironmentSchema: body.EnvironmentSchema, WorkflowTimeouts: body.WorkflowTimeouts,
				DeviceID: device, Body: body.Body, ConnectionID: body.ConnectionID}, s.connections())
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

// TakeQueuedSteering only hands the owned head back to the desktop already
// running the initiating prompt. It never broadcasts steering to another host.
func (s *AgentThreadService) TakeQueuedSteering() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body db.AgentQueueSteer
		if err := decodeJSONUpTo(w, r, &body, 2048); err != nil {
			return
		}
		device, ok := sessionDevice(w, r, s.database, at.userID)
		if !ok {
			return
		}
		saved, err := s.database.TakeQueuedSteering(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, chi.URLParam(r, "entryID"), currentSessionHash(r), device, body, s.connections())
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	}
}
