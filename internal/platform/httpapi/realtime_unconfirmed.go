package api

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

// unconfirmedFrames are what a device hears before it is confirmed. A host's answer is only ever about its own question.
var unconfirmedFrames = map[string]bool{
	"replay": true, "event": true, "pong": true, "typing": true, "presence": true, "profile": true, "voice": true,
	"voice.full": true, "status": true, "status.mine": true, "call.ring": true, "call.ring_ended": true,
	"call.moved": true, "call.deafened": true, "host.answer": true,
}

// unconfirmedEvent holds for what happens in a Space outside its agents' work.
func unconfirmedEvent(eventType string) bool {
	return !strings.HasPrefix(eventType, db.SharedWorkspaceEvent) && !strings.HasPrefix(eventType, "project.workflow.")
}

func forUnconfirmed(payload []byte) bool {
	var frame struct {
		Type   string `json:"type"`
		Action string `json:"action"`
		Event  struct {
			Type string `json:"type"`
		} `json:"event"`
	}
	if json.Unmarshal(payload, &frame) != nil {
		return false
	}
	if frame.Type == "control" {
		return frame.Action == "library.changed"
	}
	if !unconfirmedFrames[frame.Type] {
		return false
	}
	return frame.Type != "event" || (frame.Event.Type != "" && unconfirmedEvent(frame.Event.Type))
}

// heardBy leaves out what a device may not hear yet.
func heardBy(client *RealtimeClient, events []db.SpaceEvent) []db.SpaceEvent {
	if !client.unconfirmed.Load() {
		return events
	}
	heard := make([]db.SpaceEvent, 0, len(events))
	for _, event := range events {
		if unconfirmedEvent(event.EventType) {
			heard = append(heard, event)
		}
	}
	return heard
}

// refuseUnconfirmed keeps a device that waits to be confirmed away from the person's computers. It answers whether the
// message was dealt with. The device may have been confirmed since it connected, so that is read again.
func (s *RealtimeService) refuseUnconfirmed(client *RealtimeClient, payload []byte) bool {
	if !client.unconfirmed.Load() {
		return false
	}
	var frame struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(payload, &frame) != nil ||
		(!strings.HasPrefix(frame.Type, "host.") && !strings.HasPrefix(frame.Type, "device.")) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	confirmed, err := s.database.RealtimeSessionConfirmed(ctx, client.UserID, client.SessionID)
	if err != nil {
		log.Printf("Realtime device confirmation for user %s: %v", client.UserID, err)
	}
	if err == nil && confirmed {
		client.unconfirmed.Store(false)
		return false
	}
	if frame.Type == "host.request" && hostIDPattern.MatchString(frame.RequestID) {
		s.refuseHostRequest(client, frame.RequestID, "device_confirmation_required")
	}
	return true
}
