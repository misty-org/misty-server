package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

var realtimeReset = []byte(`{"type":"replay","events":[],"resync_required":true}`)

func forHost(payload []byte) bool {
	var frame struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &frame) != nil {
		return false
	}
	return frame.Type == "agent_stop" || frame.Type == "agent_answer" || frame.Type == "agent_steer" || frame.Type == "event" || frame.Type == "device.refused" || strings.HasPrefix(frame.Type, "host.")
}

// first holds for what must not wait behind anything else on a connection: stopping work, and who may do what.
func first(payload []byte) bool {
	var frame struct {
		Type string `json:"type"`
		Op   string `json:"op"`
	}
	if !bytes.Contains(payload, []byte(`"control"`)) && !bytes.Contains(payload, []byte(hostSpaceAccess)) && !bytes.Contains(payload, []byte(`"turn.stop"`)) {
		return false
	}
	if json.Unmarshal(payload, &frame) != nil {
		return false
	}
	return frame.Type == "control" || frame.Type == hostSpaceAccess || frame.Op == "turn.stop"
}

func (s *RealtimeService) deliver(client *RealtimeClient, payload []byte) {
	if client.host && !forHost(payload) {
		return
	}
	if client.unconfirmed.Load() && !forUnconfirmed(payload) {
		return
	}
	select {
	case <-client.Done:
		return
	default:
	}
	lane := client.Send
	if client.First != nil && first(payload) {
		lane = client.First
	}
	select {
	case lane <- payload:
	default:
		if client.conn != nil {
			_ = client.conn.Close()
		}
		s.Unregister(client)
	}
}

func (s *RealtimeService) broadcastReset() {
	s.Mu.RLock()
	clients := make([]*RealtimeClient, 0, len(s.clients))
	for client := range s.clients {
		clients = append(clients, client)
	}
	s.Mu.RUnlock()
	for _, client := range clients {
		s.deliver(client, realtimeReset)
	}
}

// eventsAtOnce is how many events one read of the database takes. More wait their turn, in order.
const eventsAtOnce = 200

// queueEvent hands an event to the one that tells everyone, so nothing that must be heard at once waits behind it.
func (s *RealtimeService) queueEvent(eventID int64) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.events = append(s.events, eventID)
	if !s.telling {
		s.telling = true
		go s.tellEvents()
	}
}

func (s *RealtimeService) tellEvents() {
	for {
		s.eventsMu.Lock()
		now := s.events[:min(len(s.events), eventsAtOnce)]
		s.events = s.events[len(now):]
		s.telling = len(now) > 0
		s.eventsMu.Unlock()
		if len(now) == 0 {
			return
		}
		s.BroadcastEvents(now...)
	}
}

func (s *RealtimeService) BroadcastEvents(eventIDs ...int64) {
	s.Mu.RLock()
	empty := len(s.clients) == 0
	s.Mu.RUnlock()
	if empty {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events, err := s.database.LiveEvents(ctx, eventIDs, func(userID string) bool {
		s.Mu.RLock()
		defer s.Mu.RUnlock()
		return len(s.clientsByUser[userID]) > 0
	})
	if err != nil {
		log.Printf("Live updates %v: %v", eventIDs, err)
		s.broadcastReset()
		return
	}
	for _, event := range events {
		payload, err := json.Marshal(map[string]any{"type": "event", "event": event.Event})
		if err != nil {
			s.broadcastReset()
			return
		}
		for _, client := range s.clientsOf(event.UserIDs) {
			if wantsEvent(client, event.Event.EventType) {
				s.deliver(client, payload)
			}
		}
	}
}

func (s *RealtimeService) clientsOf(userIDs []string) []*RealtimeClient {
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	clients := []*RealtimeClient{}
	for _, userID := range userIDs {
		for client := range s.clientsByUser[userID] {
			clients = append(clients, client)
		}
	}
	return clients
}

// wantsEvent holds for what a connection asked to hear. A computer also takes its part in shared workspaces.
func wantsEvent(client *RealtimeClient, eventType string) bool {
	return client.eventPrefix == "" || strings.HasPrefix(eventType, client.eventPrefix) || (client.host && eventType == db.SharedWorkspaceEvent)
}

func (s *RealtimeService) ViewerSpaceCount() int {
	if s == nil {
		return 0
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	return len(s.Viewers)
}
