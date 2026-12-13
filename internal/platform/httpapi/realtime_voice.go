package api

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"time"
)

const maxVoicePeople = 8

const voiceFramesPerSecond = 20

var voiceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type voiceMessage struct {
	Type      string `json:"type"`
	SpaceID   string `json:"space_id"`
	ChannelID string `json:"channel_id"`
}

type voicePerson struct {
	UserID string `json:"user_id"`
}

type voiceChannelPeople struct {
	ChannelID string        `json:"channel_id"`
	People    []voicePerson `json:"people"`
}

func voiceRoom(spaceID, channelID string) string {
	return "space:" + spaceID + ":voice:" + channelID
}

func (s *RealtimeService) handleVoiceMessage(client *RealtimeClient, payload []byte) bool {
	var msg voiceMessage
	if json.Unmarshal(payload, &msg) != nil {
		return false
	}
	switch msg.Type {
	case "voice", "voice.sync":
	default:
		return false
	}
	if !voiceIDPattern.MatchString(msg.SpaceID) || !s.allowVoiceFrame(client) {
		return true
	}
	switch msg.Type {
	case "voice":
		s.setVoice(client, msg)
	case "voice.sync":
		s.sendVoiceState(client, msg.SpaceID)
	}
	return true
}

func (s *RealtimeService) allowVoiceFrame(client *RealtimeClient) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if time.Since(client.voiceWindowAt) >= time.Second {
		client.voiceWindowAt = time.Now()
		client.voiceFrames = 0
	}
	if client.voiceFrames >= voiceFramesPerSecond {
		return false
	}
	client.voiceFrames++
	return true
}

func (s *RealtimeService) setVoice(client *RealtimeClient, msg voiceMessage) {
	channelID := msg.ChannelID
	if channelID != "" {
		if !voiceIDPattern.MatchString(channelID) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		allowed, err := s.database.CanJoinCall(ctx, client.UserID, voiceRoom(msg.SpaceID, channelID))
		cancel()
		if err != nil || !allowed {
			return
		}
		if s.VoiceRoomFull(voiceRoom(msg.SpaceID, channelID), client.UserID) {
			s.sendJSON(client, map[string]any{"type": "voice.full", "space_id": msg.SpaceID, "channel_id": channelID})
			return
		}
	}
	s.Mu.Lock()
	previousSpace, previousChannel := client.voiceSpaceID, client.voiceChannelID
	if channelID == "" {
		client.voiceSpaceID, client.voiceChannelID = "", ""
	} else {
		client.voiceSpaceID, client.voiceChannelID = msg.SpaceID, channelID
	}
	s.Mu.Unlock()
	if previousSpace != msg.SpaceID || previousChannel != channelID {
		s.coreVoiceLeftChannel(client.ConnectionID, previousSpace, previousChannel)
	}
	if previousSpace != "" && previousSpace != msg.SpaceID {
		go s.broadcastVoice(previousSpace, client.UserID)
	}
	// Run broadcastVoice asynchronously so the joiner's WebSocket readLoop is never
	// blocked by O(members x channels) DB checks.
	go s.broadcastVoice(msg.SpaceID, client.UserID)
}

func (s *RealtimeService) leaveVoice(client *RealtimeClient) {
	s.releaseCoreVoiceForConnection(client.ConnectionID)
	s.Mu.Lock()
	spaceID, channelID := client.voiceSpaceID, client.voiceChannelID
	client.voiceSpaceID, client.voiceChannelID = "", ""
	s.Mu.Unlock()
	s.coreVoiceLeftChannel(client.ConnectionID, spaceID, channelID)
	if spaceID != "" && s.database != nil {
		go s.broadcastVoice(spaceID, client.UserID)
	}
}

func (s *RealtimeService) voiceChannelsLocked(spaceID string) map[string][]string {
	seen := map[string]map[string]bool{}
	for client := range s.clients {
		if client.voiceSpaceID != spaceID || client.voiceChannelID == "" {
			continue
		}
		if seen[client.voiceChannelID] == nil {
			seen[client.voiceChannelID] = map[string]bool{}
		}
		seen[client.voiceChannelID][client.UserID] = true
	}
	out := map[string][]string{}
	for channelID, users := range seen {
		for userID := range users {
			out[channelID] = append(out[channelID], userID)
		}
		sort.Strings(out[channelID])
	}
	return out
}

func (s *RealtimeService) VoiceRoomFull(room, userID string) bool {
	spaceID, channelID, ok := splitVoiceRoom(room)
	if !ok {
		return false
	}
	s.Mu.RLock()
	people := s.voiceChannelsLocked(spaceID)[channelID]
	s.Mu.RUnlock()
	others := 0
	for _, id := range people {
		if id != userID {
			others++
		}
	}
	return others >= maxVoicePeople
}

func splitVoiceRoom(room string) (spaceID, channelID string, ok bool) {
	const prefix, middle = "space:", ":voice:"
	if len(room) <= len(prefix) || room[:len(prefix)] != prefix {
		return "", "", false
	}
	rest := room[len(prefix):]
	for index := 0; index+len(middle) <= len(rest); index++ {
		if rest[index:index+len(middle)] == middle {
			spaceID, channelID = rest[:index], rest[index+len(middle):]
			return spaceID, channelID, voiceIDPattern.MatchString(spaceID) && voiceIDPattern.MatchString(channelID)
		}
	}
	return "", "", false
}

func (s *RealtimeService) voiceStateFor(ctx context.Context, userID, spaceID string, channels map[string][]string) []voiceChannelPeople {
	ids := make([]string, 0, len(channels))
	for channelID := range channels {
		ids = append(ids, channelID)
	}
	sort.Strings(ids)
	out := []voiceChannelPeople{}
	for _, channelID := range ids {
		allowed, err := s.database.CanJoinCall(ctx, userID, voiceRoom(spaceID, channelID))
		if err != nil || !allowed {
			continue
		}
		people := make([]voicePerson, 0, len(channels[channelID]))
		for _, id := range channels[channelID] {
			people = append(people, voicePerson{UserID: id})
		}
		out = append(out, voiceChannelPeople{ChannelID: channelID, People: people})
	}
	return out
}

func (s *RealtimeService) broadcastVoice(spaceID, actorUserID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	members, err := s.database.SpaceMembers(ctx, actorUserID, spaceID)
	if err != nil {
		return
	}
	s.Mu.RLock()
	channels := s.voiceChannelsLocked(spaceID)
	connected := make([]string, 0, len(members))
	actorConnected := false
	for _, member := range members {
		if s.appConnectedLocked(member.UserID) {
			if member.UserID == actorUserID {
				actorConnected = true
			} else {
				connected = append(connected, member.UserID)
			}
		}
	}
	s.Mu.RUnlock()
	// Always deliver to the actor first so the joining client's joined() check resolves
	// immediately before fanning out to the rest of the Space.
	if actorConnected {
		connected = append([]string{actorUserID}, connected...)
	}
	for _, userID := range connected {
		payload, err := json.Marshal(map[string]any{
			"type": "voice", "space_id": spaceID, "channels": s.voiceStateFor(ctx, userID, spaceID, channels),
		})
		if err != nil {
			continue
		}
		s.SendToUsers([]string{userID}, payload)
	}
}

func (s *RealtimeService) sendVoiceState(client *RealtimeClient, spaceID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.database.SpaceByID(ctx, client.UserID, spaceID); err != nil {
		return
	}
	s.Mu.RLock()
	channels := s.voiceChannelsLocked(spaceID)
	s.Mu.RUnlock()
	s.sendJSON(client, map[string]any{
		"type": "voice", "space_id": spaceID, "channels": s.voiceStateFor(ctx, client.UserID, spaceID, channels),
	})
}

func (s *RealtimeService) sendJSON(client *RealtimeClient, message map[string]any) {
	payload, err := json.Marshal(message)
	if err == nil {
		s.deliver(client, payload)
	}
}

func (s *RealtimeService) clearVoiceFor(spaceID string, userIDs []string) {
	if s == nil || spaceID == "" || len(userIDs) == 0 {
		return
	}
	gone := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		gone[id] = true
	}
	s.Mu.Lock()
	changed := false
	actor := ""
	fallbackActor := ""
	for client := range s.clients {
		if gone[client.UserID] {
			if client.voiceSpaceID == spaceID {
				client.voiceSpaceID, client.voiceChannelID = "", ""
				changed = true
			}
			continue
		}
		if actor == "" && (client.voiceSpaceID == spaceID || client.viewingSpaceID == spaceID) {
			actor = client.UserID
		} else if fallbackActor == "" {
			fallbackActor = client.UserID
		}
	}
	s.Mu.Unlock()
	if actor == "" {
		actor = fallbackActor
	}
	if changed && actor != "" {
		go s.broadcastVoice(spaceID, actor)
	}
}

func (s *RealtimeService) clearVoiceInChannel(spaceID, channelID, userID string) {
	if s == nil || spaceID == "" || channelID == "" || userID == "" {
		return
	}
	s.Mu.Lock()
	changed := false
	actor := ""
	for client := range s.clients {
		if client.UserID == userID && client.voiceSpaceID == spaceID && client.voiceChannelID == channelID {
			client.voiceSpaceID, client.voiceChannelID = "", ""
			changed = true
		}
		if actor == "" && (client.UserID == userID || client.voiceSpaceID == spaceID || client.viewingSpaceID == spaceID) {
			actor = client.UserID
		}
	}
	s.Mu.Unlock()
	if changed && actor != "" {
		go s.broadcastVoice(spaceID, actor)
	}
}

func (s *RealtimeService) clearVoiceChannel(spaceID, channelID string) {
	if s == nil || spaceID == "" || channelID == "" {
		return
	}
	s.Mu.Lock()
	changed := false
	actor := ""
	for client := range s.clients {
		if client.voiceSpaceID == spaceID && client.voiceChannelID == channelID {
			client.voiceSpaceID, client.voiceChannelID = "", ""
			changed = true
			if actor == "" {
				actor = client.UserID
			}
		} else if actor == "" && (client.voiceSpaceID == spaceID || client.viewingSpaceID == spaceID) {
			actor = client.UserID
		}
	}
	s.Mu.Unlock()
	if changed && actor != "" {
		go s.broadcastVoice(spaceID, actor)
	}
}
