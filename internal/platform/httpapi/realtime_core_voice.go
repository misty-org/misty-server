package api

import (
	"bytes"
	"encoding/json"
	"time"
)

const coreVoiceIdleAfter = 5 * time.Minute

type coreVoiceWaiter struct {
	UserID       string
	ConnectionID string
}

type coreVoiceTurn struct {
	SpaceID      string
	ChannelID    string
	UserID       string
	ConnectionID string
	State        string // "listening" | "thinking" | "speaking"
	Queue        []coreVoiceWaiter
}

func coreVoiceKey(spaceID, channelID string) string {
	return spaceID + ":" + channelID
}

func (s *RealtimeService) handleCoreVoiceMessage(client *RealtimeClient, payload []byte) bool {
	if !bytes.Contains(payload, []byte(`"core.voice.`)) {
		return false
	}
	var msg struct {
		Type      string `json:"type"`
		SpaceID   string `json:"space_id"`
		ChannelID string `json:"channel_id"`
		State     string `json:"state"`
	}
	if json.Unmarshal(payload, &msg) != nil {
		return false
	}
	switch msg.Type {
	case "core.voice.acquire", "core.voice.state", "core.voice.release", "core.voice.sync", "core.voice.join", "core.voice.leave":
	default:
		return false
	}
	if !voiceIDPattern.MatchString(msg.SpaceID) || !voiceIDPattern.MatchString(msg.ChannelID) {
		return true
	}
	switch msg.Type {
	case "core.voice.acquire":
		s.acquireCoreVoiceTurn(client, msg.SpaceID, msg.ChannelID)
	case "core.voice.state":
		s.updateCoreVoiceState(client, msg.SpaceID, msg.ChannelID, msg.State)
	case "core.voice.release":
		s.releaseCoreVoiceTurn(client, msg.SpaceID, msg.ChannelID)
	case "core.voice.sync":
		s.sendCoreVoiceState(client, msg.SpaceID, msg.ChannelID)
	case "core.voice.join":
		s.setCoreVoiceJoined(client, msg.SpaceID, msg.ChannelID, true)
	case "core.voice.leave":
		s.setCoreVoiceJoined(client, msg.SpaceID, msg.ChannelID, false)
	}
	return true
}

func (s *RealtimeService) setCoreVoiceJoined(client *RealtimeClient, spaceID, channelID string, joined bool) {
	key := coreVoiceKey(spaceID, channelID)
	s.Mu.Lock()
	if client.voiceSpaceID != spaceID || client.voiceChannelID != channelID {
		s.Mu.Unlock()
		return
	}
	if joined {
		if s.coreVoiceJoined == nil {
			s.coreVoiceJoined = map[string]bool{}
		}
		s.coreVoiceJoined[key] = true
		s.startCoreVoiceIdleLocked(spaceID, channelID)
	} else {
		s.dismissCoreVoiceLocked(key)
	}
	snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
	targets := s.voiceChannelClientsLocked(spaceID, channelID)
	s.Mu.Unlock()
	s.deliverToMany(targets, snapshot)
}

func (s *RealtimeService) InCoreVoiceCall(userID, spaceID string) bool {
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	for c := range s.clients {
		if c.UserID == userID && c.voiceSpaceID == spaceID && c.voiceChannelID != "" &&
			s.coreVoiceJoined[coreVoiceKey(spaceID, c.voiceChannelID)] {
			return true
		}
	}
	return false
}

func (s *RealtimeService) dismissCoreVoiceLocked(key string) {
	delete(s.coreVoiceJoined, key)
	delete(s.coreVoiceTurns, key)
	s.stopCoreVoiceIdleLocked(key)
}

func (s *RealtimeService) stopCoreVoiceIdleLocked(key string) {
	if timer := s.coreVoiceIdle[key]; timer != nil {
		timer.Stop()
		delete(s.coreVoiceIdle, key)
	}
}

func (s *RealtimeService) startCoreVoiceIdleLocked(spaceID, channelID string) {
	key := coreVoiceKey(spaceID, channelID)
	s.stopCoreVoiceIdleLocked(key)
	if s.coreVoiceIdle == nil {
		s.coreVoiceIdle = map[string]*time.Timer{}
	}
	var timer *time.Timer
	timer = time.AfterFunc(coreVoiceIdleAfter, func() {
		s.Mu.Lock()
		if s.coreVoiceIdle[key] != timer || s.coreVoiceTurns[key] != nil {
			s.Mu.Unlock()
			return
		}
		s.dismissCoreVoiceLocked(key)
		snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
		targets := s.voiceChannelClientsLocked(spaceID, channelID)
		s.Mu.Unlock()
		s.deliverToMany(targets, snapshot)
	})
	s.coreVoiceIdle[key] = timer
}

func (s *RealtimeService) coreVoiceLeftChannel(connectionID, spaceID, channelID string) {
	if channelID == "" {
		return
	}
	key := coreVoiceKey(spaceID, channelID)
	s.Mu.Lock()
	changed := s.releaseCoreVoiceKeyLocked(key, connectionID)
	targets := s.voiceChannelClientsLocked(spaceID, channelID)
	if len(targets) == 0 {
		s.dismissCoreVoiceLocked(key)
	}
	snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
	s.Mu.Unlock()
	if changed {
		s.deliverToMany(targets, snapshot)
	}
}

func (s *RealtimeService) acquireCoreVoiceTurn(client *RealtimeClient, spaceID, channelID string) {
	key := coreVoiceKey(spaceID, channelID)
	s.Mu.Lock()
	if s.coreVoiceTurns == nil {
		s.coreVoiceTurns = map[string]*coreVoiceTurn{}
	}
	turn := s.coreVoiceTurns[key]
	if turn == nil {
		s.coreVoiceTurns[key] = &coreVoiceTurn{
			SpaceID:      spaceID,
			ChannelID:    channelID,
			UserID:       client.UserID,
			ConnectionID: client.ConnectionID,
			State:        "listening",
		}
		snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
		targets := s.voiceChannelClientsLocked(spaceID, channelID)
		s.Mu.Unlock()
		s.deliverToMany(targets, snapshot)
		return
	}
	if turn.ConnectionID == client.ConnectionID {
		turn.State = "listening"
		snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
		targets := s.voiceChannelClientsLocked(spaceID, channelID)
		s.Mu.Unlock()
		s.deliverToMany(targets, snapshot)
		return
	}
	// Another person holds Core's turn: enqueue this caller and tell them who holds it.
	already := false
	for _, w := range turn.Queue {
		if w.ConnectionID == client.ConnectionID {
			already = true
			break
		}
	}
	if !already {
		turn.Queue = append(turn.Queue, coreVoiceWaiter{UserID: client.UserID, ConnectionID: client.ConnectionID})
	}
	holderUserID := turn.UserID
	snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
	targets := s.voiceChannelClientsLocked(spaceID, channelID)
	s.Mu.Unlock()

	busy, _ := json.Marshal(map[string]any{
		"type":           "core.voice.busy",
		"space_id":       spaceID,
		"channel_id":     channelID,
		"holder_user_id": holderUserID,
		"queued":         true,
	})
	s.deliver(client, busy)
	s.deliverToMany(targets, snapshot)
}

func (s *RealtimeService) updateCoreVoiceState(client *RealtimeClient, spaceID, channelID, state string) {
	switch state {
	case "deafened":
		s.releaseCoreVoiceTurn(client, spaceID, channelID)
		return
	case "listening", "thinking", "speaking":
	default:
		return
	}
	key := coreVoiceKey(spaceID, channelID)
	s.Mu.Lock()
	turn := s.coreVoiceTurns[key]
	if turn == nil || turn.ConnectionID != client.ConnectionID {
		s.Mu.Unlock()
		return
	}
	turn.State = state
	snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
	targets := s.voiceChannelClientsLocked(spaceID, channelID)
	s.Mu.Unlock()
	s.deliverToMany(targets, snapshot)
}

func (s *RealtimeService) releaseCoreVoiceTurn(client *RealtimeClient, spaceID, channelID string) {
	key := coreVoiceKey(spaceID, channelID)
	s.Mu.Lock()
	changed := s.releaseCoreVoiceKeyLocked(key, client.ConnectionID)
	if !changed {
		s.Mu.Unlock()
		return
	}
	if s.coreVoiceTurns[key] == nil && s.coreVoiceJoined[key] {
		s.startCoreVoiceIdleLocked(spaceID, channelID)
	}
	snapshot := s.coreVoiceStatePayloadLocked(spaceID, channelID)
	targets := s.voiceChannelClientsLocked(spaceID, channelID)
	s.Mu.Unlock()
	s.deliverToMany(targets, snapshot)
}

func (s *RealtimeService) releaseCoreVoiceForConnection(connectionID string) {
	if connectionID == "" {
		return
	}
	type broadcast struct {
		targets []*RealtimeClient
		payload []byte
	}
	var pending []broadcast
	s.Mu.Lock()
	for key, turn := range s.coreVoiceTurns {
		spaceID, channelID := turn.SpaceID, turn.ChannelID
		if s.releaseCoreVoiceKeyLocked(key, connectionID) {
			pending = append(pending, broadcast{
				targets: s.voiceChannelClientsLocked(spaceID, channelID),
				payload: s.coreVoiceStatePayloadLocked(spaceID, channelID),
			})
		}
	}
	s.Mu.Unlock()
	for _, b := range pending {
		s.deliverToMany(b.targets, b.payload)
	}
}

func (s *RealtimeService) releaseCoreVoiceKeyLocked(key, connectionID string) bool {
	turn := s.coreVoiceTurns[key]
	if turn == nil {
		return false
	}
	if turn.ConnectionID != connectionID {
		filtered := turn.Queue[:0]
		removed := false
		for _, w := range turn.Queue {
			if w.ConnectionID == connectionID {
				removed = true
				continue
			}
			filtered = append(filtered, w)
		}
		turn.Queue = filtered
		return removed
	}
	// Promote next live waiter in the channel if any.
	for len(turn.Queue) > 0 {
		next := turn.Queue[0]
		turn.Queue = turn.Queue[1:]
		if c := s.connections[next.ConnectionID]; c != nil {
			turn.UserID = next.UserID
			turn.ConnectionID = next.ConnectionID
			turn.State = "listening"
			return true
		}
	}
	delete(s.coreVoiceTurns, key)
	return true
}

func (s *RealtimeService) sendCoreVoiceState(client *RealtimeClient, spaceID, channelID string) {
	s.Mu.RLock()
	payload := s.coreVoiceStatePayloadLocked(spaceID, channelID)
	s.Mu.RUnlock()
	s.deliver(client, payload)
}

func (s *RealtimeService) coreVoiceStatePayloadLocked(spaceID, channelID string) []byte {
	turn := s.coreVoiceTurns[coreVoiceKey(spaceID, channelID)]
	state := "deafened"
	var holder any
	queued := []string{}
	if turn != nil {
		state = turn.State
		holder = turn.UserID
		for _, w := range turn.Queue {
			queued = append(queued, w.UserID)
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"type":            "core.voice.state",
		"space_id":        spaceID,
		"channel_id":      channelID,
		"state":           state,
		"holder_user_id":  holder,
		"queued_user_ids": queued,
		"joined":          s.coreVoiceJoined[coreVoiceKey(spaceID, channelID)],
	})
	return payload
}

func (s *RealtimeService) voiceChannelClientsLocked(spaceID, channelID string) []*RealtimeClient {
	out := []*RealtimeClient{}
	for c := range s.clients {
		if c.voiceSpaceID == spaceID && c.voiceChannelID == channelID {
			out = append(out, c)
		}
	}
	return out
}

func (s *RealtimeService) deliverToMany(targets []*RealtimeClient, payload []byte) {
	for _, c := range targets {
		s.deliver(c, payload)
	}
}
