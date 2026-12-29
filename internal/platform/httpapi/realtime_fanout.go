package api

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	realtimeFanoutTyping       = "realtime.typing"
	realtimeFanoutStatus       = "realtime.status"
	realtimeFanoutProfile      = "realtime.profile"
	realtimeFanoutLive         = "realtime.live"
	realtimeFanoutVoice        = "realtime.voice"
	realtimeFanoutVoiceClear   = "realtime.voice_clear"
	realtimeFanoutDeviceRemove = "realtime.device_removed"

	realtimeFanoutQueueLimit = 512
	realtimeFanoutChunkBytes = 7000
	realtimeFanoutTimeout    = 2 * time.Second
)

type realtimeFanout struct {
	Type      string              `json:"type"`
	Origin    string              `json:"origin"`
	SpaceID   string              `json:"space_id,omitempty"`
	ChannelID string              `json:"channel_id,omitempty"`
	UserID    string              `json:"user_id,omitempty"`
	UserIDs   []string            `json:"user_ids,omitempty"`
	DeviceID  string              `json:"device_id,omitempty"`
	Frame     json.RawMessage     `json:"frame,omitempty"`
	Channels  map[string][]string `json:"channels,omitempty"`
}

func (s *RealtimeService) publishFanout(msg realtimeFanout) {
	if s == nil || s.notifyControl == nil {
		return
	}
	msg.Origin = s.instanceID
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if len(raw) > db.SpaceControlLimit {
		log.Printf("realtime fanout %s dropped: payload %d bytes exceeds limit", msg.Type, len(raw))
		return
	}
	s.enqueueFanout(raw)
}

func (s *RealtimeService) publishFanoutToUsers(eventType string, userIDs []string, frame []byte) {
	if s == nil || s.notifyControl == nil || len(userIDs) == 0 || len(frame) == 0 {
		return
	}
	base, err := json.Marshal(realtimeFanout{
		Type:   eventType,
		Origin: s.instanceID,
		Frame:  json.RawMessage(frame),
	})
	if err != nil {
		return
	}
	// Reserve room for `,"user_ids":[...]`
	overhead := len(base) + len(`,"user_ids":[]`)
	if overhead >= realtimeFanoutChunkBytes {
		log.Printf("realtime fanout %s dropped: frame %d bytes exceeds limit", eventType, len(frame))
		return
	}
	for start := 0; start < len(userIDs); {
		end := start
		size := overhead
		for end < len(userIDs) {
			entryBytes := len(userIDs[end]) + 3 // quotes + comma
			if end > start && size+entryBytes > realtimeFanoutChunkBytes {
				break
			}
			size += entryBytes
			end++
		}
		s.publishFanout(realtimeFanout{
			Type:    eventType,
			UserIDs: userIDs[start:end],
			Frame:   json.RawMessage(frame),
		})
		start = end
	}
}

func (s *RealtimeService) publishVoiceClearUsers(spaceID string, userIDs []string) {
	if s == nil || s.notifyControl == nil || spaceID == "" || len(userIDs) == 0 {
		return
	}
	base, err := json.Marshal(realtimeFanout{
		Type:    realtimeFanoutVoiceClear,
		Origin:  s.instanceID,
		SpaceID: spaceID,
	})
	if err != nil {
		return
	}
	overhead := len(base) + len(`,"user_ids":[]`)
	for start := 0; start < len(userIDs); {
		end := start
		size := overhead
		for end < len(userIDs) {
			entryBytes := len(userIDs[end]) + 3
			if end > start && size+entryBytes > realtimeFanoutChunkBytes {
				break
			}
			size += entryBytes
			end++
		}
		s.publishFanout(realtimeFanout{
			Type:    realtimeFanoutVoiceClear,
			SpaceID: spaceID,
			UserIDs: userIDs[start:end],
		})
		start = end
	}
}

func (s *RealtimeService) enqueueFanout(raw []byte) {
	s.fanoutMu.Lock()
	if s.fanoutClosed || len(s.fanoutQueue) >= realtimeFanoutQueueLimit {
		s.fanoutMu.Unlock()
		return
	}
	s.fanoutQueue = append(s.fanoutQueue, raw)
	if !s.fanoutRunning {
		s.fanoutRunning = true
		s.fanoutWG.Add(1)
		go s.drainFanout()
	}
	s.fanoutMu.Unlock()
}

func (s *RealtimeService) drainFanout() {
	defer s.fanoutWG.Done()
	for {
		s.fanoutMu.Lock()
		if s.fanoutClosed || len(s.fanoutQueue) == 0 {
			s.fanoutQueue = nil
			s.fanoutRunning = false
			s.fanoutMu.Unlock()
			return
		}
		payload := s.fanoutQueue[0]
		s.fanoutQueue[0] = nil
		s.fanoutQueue = s.fanoutQueue[1:]
		if len(s.fanoutQueue) == 0 {
			s.fanoutQueue = nil
		}
		notify := s.notifyControl
		baseCtx := s.fanoutCtx
		s.fanoutMu.Unlock()

		if notify == nil {
			continue
		}
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		if baseCtx.Err() != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(baseCtx, realtimeFanoutTimeout)
		if err := notify(ctx, payload); err != nil && baseCtx.Err() == nil {
			log.Printf("realtime control fanout: %v", err)
		}
		cancel()
	}
}

func (s *RealtimeService) handleFanout(payload []byte) bool {
	var msg realtimeFanout
	if json.Unmarshal(payload, &msg) != nil || !strings.HasPrefix(msg.Type, "realtime.") {
		return false
	}
	if msg.Origin == "" || msg.Origin == s.instanceID {
		return true
	}
	switch msg.Type {
	case realtimeFanoutTyping, realtimeFanoutStatus, realtimeFanoutProfile, realtimeFanoutLive:
		if len(msg.UserIDs) > 0 && len(msg.Frame) > 0 {
			s.SendToUsers(msg.UserIDs, msg.Frame)
		}
	case realtimeFanoutDeviceRemove:
		if msg.UserID != "" && msg.DeviceID != "" {
			s.applyDeviceRemoved(msg.UserID, msg.DeviceID)
		}
	case realtimeFanoutVoice:
		s.applyRemoteVoice(msg.Origin, msg.SpaceID, msg.UserID, msg.Channels)
	case realtimeFanoutVoiceClear:
		s.applyRemoteVoiceClear(msg.SpaceID, msg.ChannelID, msg.UserID, msg.UserIDs)
	}
	return true
}
