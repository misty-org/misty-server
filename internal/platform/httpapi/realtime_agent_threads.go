package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	agentTurnEventLimit = 16 << 10
	threadReadersFresh  = 2 * time.Second
)

type threadReaders struct {
	users []string
	at    time.Time
}

type agentThreadFrame struct {
	Force        bool            `json:"force"`
	MessageID    string          `json:"message_id"`
	InvocationID string          `json:"invocation_id"`
	DecisionID   string          `json:"decision_id"`
	ClientNonce  string          `json:"client_nonce"`
	Type         string          `json:"type"`
	ThreadID     string          `json:"thread_id"`
	TurnNonce    string          `json:"turn_nonce"`
	Event        json.RawMessage `json:"event"`
	RequestID    string          `json:"request_id"`
	Decision     json.RawMessage `json:"decision"`
	Text         string          `json:"text"`
}

type agentAnswerDecision struct {
	Kind     string          `json:"kind,omitempty"`
	Answer   json.RawMessage `json:"answer,omitempty"`
	Decision string          `json:"decision,omitempty"`
	Note     string          `json:"note,omitempty"`
}

var agentAnswerDecisions = map[string]bool{
	"allow_once": true, "allow_thread": true, "allow_always": true,
	"deny": true, "deny_with_note": true, "cancel": true,
}

const agentAnswerNoteLimit = 8000

func newRealtimeInstanceID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func (s *RealtimeService) newConnectionID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return s.instanceID + "." + hex.EncodeToString(raw)
}

func (s *RealtimeService) holdInstance() error {
	if s.database == nil || s.database.Conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := s.database.Conn.Conn(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext($1))`, db.AgentRealtimeInstanceLock(s.instanceID)); err != nil {
		_ = conn.Close()
		return err
	}
	s.instanceLock = conn
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := s.database.ReleaseDeadAgentLeases(ctx, s.instanceID); err != nil {
			log.Printf("releasing the runs of stopped servers: %v", err)
		}
		s.clearDeadPresence()
	}()
	return nil
}

func (s *RealtimeService) Live(userID, connectionID string) bool {
	if s == nil {
		return false
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	client := s.connections[connectionID]
	return client != nil && client.UserID == userID && (client.sessionClient == db.SessionClientDesktop || client.sessionClient == db.SessionClientHost)
}

func (s *RealtimeService) UserLive(userID string) bool {
	if s == nil {
		return false
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	for client := range s.clientsByUser[userID] {
		if !client.host {
			return true
		}
	}
	return false
}

func (s *RealtimeService) appConnectedLocked(userID string) bool {
	for client := range s.clientsByUser[userID] {
		if !client.host {
			return true
		}
	}
	return false
}

func (s *RealtimeService) Holder(connectionID string) (bool, bool) {
	if s == nil || db.AgentConnectionInstance(connectionID) != s.instanceID {
		return false, false
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	return true, s.connections[connectionID] != nil
}

func (s *RealtimeService) holdAgentLease(connectionID, threadID string) {
	if s == nil {
		return
	}
	s.Mu.Lock()
	client := s.connections[connectionID]
	held := client != nil
	if held {
		if client.agentLeases == nil {
			client.agentLeases = map[string]bool{}
		}
		client.agentLeases[threadID] = true
	}
	s.Mu.Unlock()
	if !held {
		go s.releaseAgentLeases(connectionID, []string{threadID})
	}
	s.forgetThreadReaders(threadID)
}

func (s *RealtimeService) dropAgentLease(connectionID, threadID string) {
	if s == nil {
		return
	}
	s.Mu.Lock()
	if client := s.connections[connectionID]; client != nil {
		delete(client.agentLeases, threadID)
	}
	s.Mu.Unlock()
}

func (s *RealtimeService) releaseAgentLeases(connectionID string, threadIDs []string) {
	if s.database == nil {
		return
	}
	for _, threadID := range threadIDs {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if _, err := s.database.ReleaseAgentLease(ctx, threadID, connectionID); err != nil {
			log.Printf("releasing the run of thread %s: %v", threadID, err)
		}
		cancel()
	}
}

func (s *RealtimeService) forgetThreadReaders(threadID string) {
	if s == nil {
		return
	}
	s.readersMu.Lock()
	delete(s.threadReaders, threadID)
	s.readersMu.Unlock()
}

func (s *RealtimeService) readersOf(threadID string) ([]string, error) {
	s.readersMu.Lock()
	cached, ok := s.threadReaders[threadID]
	s.readersMu.Unlock()
	if ok && time.Since(cached.at) < threadReadersFresh {
		return cached.users, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	users, err := s.database.AgentThreadReaders(ctx, threadID)
	if err != nil {
		return nil, err
	}
	s.readersMu.Lock()
	s.threadReaders[threadID] = threadReaders{users: users, at: time.Now()}
	s.readersMu.Unlock()
	return users, nil
}

func parseAgentTurnEvent(frame agentThreadFrame) bool {
	if frame.ThreadID == "" || len(frame.ThreadID) > 128 || frame.TurnNonce == "" || len(frame.TurnNonce) > 128 {
		return false
	}
	return len(frame.Event) > 0 && len(frame.Event) <= agentTurnEventLimit && json.Valid(frame.Event) && string(frame.Event) != "null"
}

func (s *RealtimeService) handleAgentThreadMessage(client *RealtimeClient, payload []byte) bool {
	var frame agentThreadFrame
	if json.Unmarshal(payload, &frame) != nil {
		return false
	}
	switch frame.Type {
	case "agent_turn_event":
		s.relayAgentTurnEvent(client, frame)
	case "agent_stop":
		s.stopAgentTurn(client, frame)
	case "agent_steer":
		s.steerAgentTurn(client, frame)
	case "agent_answer":
		s.answerAgentRequest(client, frame)
	case "agent_answer_ack":
		s.acknowledgeAgentAnswer(client, frame)
	case "agent_turn_state":
		s.setAgentTurnState(client, payload)
	default:
		return false
	}
	return true
}

func (s *RealtimeService) relayAgentTurnEvent(client *RealtimeClient, frame agentThreadFrame) {
	if !parseAgentTurnEvent(frame) {
		return
	}
	s.Mu.RLock()
	holds := client.agentLeases[frame.ThreadID]
	s.Mu.RUnlock()
	if !holds || s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	readers, err := s.database.AgentRunReaders(ctx, client.UserID, client.ConnectionID, frame.ThreadID)
	if err != nil {
		return
	}
	out, err := json.Marshal(map[string]any{
		"type": "agent_turn_event", "thread_id": frame.ThreadID, "turn_nonce": frame.TurnNonce,
		"event": frame.Event, "user_id": client.UserID,
	})
	if err != nil {
		return
	}
	s.Mu.RLock()
	targets := make([]*RealtimeClient, 0)
	for _, userID := range readers {
		for target := range s.clientsByUser[userID] {
			if target != client && !target.host {
				targets = append(targets, target)
			}
		}
	}
	s.Mu.RUnlock()
	for _, target := range targets {
		s.deliver(target, out)
	}
	s.relayAgentFrame(db.AgentRelay{Kind: "stream", Thread: frame.ThreadID, Actor: client.UserID, Connection: client.ConnectionID, Body: out, Readers: readers})
}

func (s *RealtimeService) stopAgentTurn(client *RealtimeClient, frame agentThreadFrame) {
	threadID := frame.ThreadID
	if frame.MessageID == "" {
		return
	}
	if threadID == "" || len(threadID) > 128 || s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connectionID, prompt, err := s.database.ControlAgentRun(ctx, client.UserID, threadID, frame.MessageID, true)
	if err != nil {
		return
	}
	out, err := json.Marshal(map[string]any{"type": "agent_stop", "force": frame.Force, "thread_id": threadID, "message_id": prompt, "by_user_id": client.UserID})
	if err != nil {
		return
	}
	if holder := s.localConnection(connectionID); holder != nil {
		if holder.UserID == client.UserID {
			s.deliver(holder, out)
		}
		return
	}
	s.relayAgentFrame(db.AgentRelay{Kind: "stop", Actor: client.UserID, Thread: threadID, Message: prompt, Connection: connectionID, Body: out})
}

func parseAgentAnswer(frame agentThreadFrame) (agentAnswerDecision, bool) {
	var decision agentAnswerDecision
	if frame.ThreadID == "" || len(frame.ThreadID) > 128 || frame.RequestID == "" || len(frame.RequestID) > 256 {
		return decision, false
	}
	if len(frame.Decision) == 0 || len(frame.Decision) > agentTurnEventLimit || json.Unmarshal(frame.Decision, &decision) != nil {
		return decision, false
	}
	if decision.Kind == "input" {
		if decision.Decision != "" || decision.Note != "" || len(decision.Answer) == 0 {
			return decision, false
		}
		var answers map[string]json.RawMessage
		if json.Unmarshal(decision.Answer, &answers) != nil {
			return decision, false
		}
		decision.Answer, _ = json.Marshal(answers)
		return decision, true
	}
	if decision.Kind != "" || decision.Answer != nil {
		return decision, false
	}
	if !agentAnswerDecisions[decision.Decision] || len([]rune(decision.Note)) > agentAnswerNoteLimit {
		return decision, false
	}
	if decision.Decision != "deny_with_note" {
		decision.Note = ""
	} else if decision.Note == "" {
		return decision, false
	}
	return decision, true
}

func (s *RealtimeService) answerAgentRequest(client *RealtimeClient, frame agentThreadFrame) {
	decision, ok := parseAgentAnswer(frame)
	if !ok {
		s.refuseAgentAnswer(client, frame, "invalid")
		return
	}
	if s.database == nil {
		s.refuseAgentAnswer(client, frame, "not_running")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := json.Marshal(decision)
	if err != nil {
		s.refuseAgentAnswer(client, frame, "invalid")
		return
	}
	a, err := s.database.DecideAgentRequest(ctx, client.UserID, frame.ThreadID, frame.InvocationID, frame.RequestID, frame.ClientNonce, raw)
	if err != nil {
		code := "not_running"
		switch {
		case errors.Is(err, db.ErrSpaceForbidden):
			code = "forbidden"
		case errors.Is(err, db.ErrAgentRequestStale):
			code = "stale"
		case errors.Is(err, db.ErrAgentAnswered):
			code = "answered"
		case errors.Is(err, db.ErrSpaceInvalid):
			code = "invalid"
		case errors.Is(err, db.ErrAgentOutcomeUnknown):
			code = "unknown_outcome"
		}
		s.refuseAgentAnswer(client, frame, code)
		return
	}
	s.agentAnswerStatus(a)
	if db.AgentConnectionInstance(a.ConnectionID) == s.instanceID {
		s.deliverAgentAnswer(ctx, a.ID)
	}
}

func (s *RealtimeService) steerAgentTurn(client *RealtimeClient, frame agentThreadFrame) {
	if frame.ThreadID == "" || len(frame.ThreadID) > 128 || s.database == nil {
		return
	}
	text := frame.Text
	if text == "" || len([]rune(text)) > agentAnswerNoteLimit {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if frame.MessageID == "" {
		return
	}
	connectionID, prompt, err := s.database.ControlAgentRun(ctx, client.UserID, frame.ThreadID, frame.MessageID, false)
	if err != nil {
		return
	}
	targets := s.answerTargets(connectionID)
	out, err := json.Marshal(map[string]any{
		"type": "agent_steer", "thread_id": frame.ThreadID, "message_id": prompt, "text": text, "by_user_id": client.UserID,
	})
	if err != nil {
		return
	}
	if len(targets) == 0 {
		s.relayAgentFrame(db.AgentRelay{Kind: "steer", Actor: client.UserID, Thread: frame.ThreadID, Message: prompt, Connection: connectionID, Body: out})
		return
	}
	for _, target := range targets {
		if target.UserID == client.UserID {
			s.deliver(target, out)
		}
	}
}

func (s *RealtimeService) answerTargets(connectionID string) []*RealtimeClient {
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	holder := s.connections[connectionID]
	if holder == nil {
		return nil
	}
	return []*RealtimeClient{holder}
}

func (s *RealtimeService) refuseAgentAnswer(client *RealtimeClient, frame agentThreadFrame, code string) {
	if frame.ThreadID == "" || len(frame.ThreadID) > 128 || frame.RequestID == "" || len(frame.RequestID) > 256 {
		return
	}
	out, err := json.Marshal(map[string]any{
		"type": "agent_answer_refused", "thread_id": frame.ThreadID, "request_id": frame.RequestID, "code": code, "invocation_id": frame.InvocationID, "client_nonce": frame.ClientNonce,
	})
	if err == nil {
		s.deliver(client, out)
	}
}
