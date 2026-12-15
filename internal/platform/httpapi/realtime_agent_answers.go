package api

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *RealtimeService) agentAnswerStatus(a db.AgentDecision) {
	a = a.Receipt()
	status, err := json.Marshal(struct {
		Type string `json:"type"`
		db.AgentDecision
	}{"agent_answer_status", a})
	if err != nil {
		return
	}
	s.Mu.RLock()
	targets := make([]*RealtimeClient, 0, len(s.clientsByUser[a.ActorID]))
	for c := range s.clientsByUser[a.ActorID] {
		if !c.host {
			targets = append(targets, c)
		}
	}
	s.Mu.RUnlock()
	for _, c := range targets {
		s.deliver(c, status)
	}
	s.relayAgentFrame(db.AgentRelay{Kind: "receipt", Actor: a.ActorID, Thread: a.ThreadID, Message: a.MessageID, Connection: a.ConnectionID, Body: status})
}

func (s *RealtimeService) acknowledgeAgentAnswer(client *RealtimeClient, frame agentThreadFrame) {
	if s.database == nil || frame.DecisionID == "" || frame.MessageID == "" || frame.RequestID == "" || frame.ThreadID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, err := s.database.AcknowledgeAgentAnswer(ctx, client.UserID, client.ConnectionID, frame.ThreadID, frame.MessageID, frame.RequestID, frame.DecisionID)
	if err == nil {
		s.agentAnswerStatus(a)
	}
}

func (s *RealtimeService) deliverAgentAnswer(ctx context.Context, id string) {
	a, err := s.database.TakeAgentAnswer(ctx, id)
	if err != nil {
		log.Print("could not claim an agent decision for delivery")
		return
	}
	if a.ID == "" || a.ExpiresAtMS <= time.Now().UnixMilli() {
		return
	}
	out, err := json.Marshal(struct {
		Type string `json:"type"`
		db.AgentDecision
	}{"agent_answer", a})
	if err != nil {
		return
	}
	for _, target := range s.answerTargets(a.ConnectionID) {
		if target.UserID == a.ActorID {
			s.deliver(target, out)
		}
	}
}

// A delivery may be missed after commit, or the initiator may be connected
// to a different realtime node than the lease. Only its owning node retries.
func (s *RealtimeService) retryAgentAnswers() {
	if s.database == nil {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			expired, err := s.database.ExpireAgentDecisions(ctx, s.instanceID)
			if err != nil {
				log.Print("could not expire agent decisions")
			} else {
				for _, decision := range expired {
					s.agentAnswerStatus(decision)
				}
			}
			ids, err := s.database.DueAgentAnswers(ctx, s.instanceID)
			if err != nil {
				log.Print("could not read the agent decision outbox")
			}
			for _, id := range ids {
				if ctx.Err() != nil {
					break
				}
				s.deliverAgentAnswer(ctx, id)
			}
			cancel()
		}
	}
}
