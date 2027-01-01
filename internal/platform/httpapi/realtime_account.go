package api

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

// hostTopics are the account's news a computer's background program needs with no window open: a run that was stopped, a
// document that changed, a question that was answered or closed, a shared chat whose people changed or in which someone
// did something, and a device that was confirmed or removed, since what a device signs counts from the one and until
// the other.
var hostTopics = []string{db.AccountTopicRuns, db.AccountTopicPermissions, db.AccountTopicBotQuestion, db.AccountTopicAgentMessages,
	db.AccountTopicSharedBuildChat, db.AccountTopicSharedBuildChatWork, db.AccountTopicDeviceConfirmed, db.AccountTopicDeviceRevoked, db.AccountTopicRecoveryCompleted}

// followAccount passes that news on until the computer hangs up. An event without an entity_id means some may have been
// missed, so everything of its type is worth another look.
func (s *RealtimeService) followAccount(client *RealtimeClient) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	events, unsubscribe, err := s.database.SubscribeAccountEvents(ctx, client.UserID)
	cancel()
	if err != nil {
		log.Printf("Realtime account events for user %s: %v", client.UserID, err)
		return
	}
	defer unsubscribe()
	for {
		select {
		case <-client.Done:
			return
		case <-s.closed:
			return
		case event := <-events:
			for _, frame := range hostNews(event) {
				s.deliver(client, frame)
			}
		}
	}
}

func hostNews(event db.AccountEvent) [][]byte {
	topics := []string{event.Topic}
	if event.Topic == "reset" {
		topics = hostTopics
	}
	frames := [][]byte{}
	for _, topic := range topics {
		if !slices.Contains(hostTopics, topic) {
			continue
		}
		frame, err := json.Marshal(map[string]any{"type": "event", "event": map[string]any{"type": topic, "entity_id": event.ID, "payload": struct{}{}}})
		if err == nil {
			frames = append(frames, frame)
		}
	}
	return frames
}
