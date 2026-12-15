package api

import (
	"context"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *RealtimeService) relayAgentFrame(f db.AgentRelay) {
	if s.listener == nil || s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.database.RelayAgentFrame(ctx, s.instanceID, f); err != nil {
		log.Print("could not relay agent event")
	}
}

func (s *RealtimeService) receiveAgentFrame(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	f, err := s.database.TakeAgentFrame(ctx, s.instanceID, id)
	if err != nil || len(f.Body) == 0 {
		return
	}
	if f.Kind == "stop" || f.Kind == "steer" {
		if holder := s.localConnection(f.Connection); holder != nil && holder.UserID == f.Actor {
			s.deliver(holder, f.Body)
		}
		return
	}
	s.Mu.RLock()
	var targets []*RealtimeClient
	for _, user := range f.Readers {
		for client := range s.clientsByUser[user] {
			if !client.host {
				targets = append(targets, client)
			}
		}
	}
	s.Mu.RUnlock()
	for _, client := range targets {
		s.deliver(client, f.Body)
	}
}
