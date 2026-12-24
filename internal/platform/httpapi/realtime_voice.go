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
	previousSpace := client.voiceSpaceID
	if channelID == "" {
		client.voiceSpaceID, client.voiceChannelID = "", ""
	} else {
		client.voiceSpaceID, client.voiceChannelID = msg.SpaceID, channelID
	}
	s.Mu.Unlock()
	if previousSpace != "" && previousSpace != msg.SpaceID {
		go s.broadcastVoice(previousSpace, client.UserID)
	}
	// Run broadcastVoice asynchronously so the joiner's WebSocket readLoop is never
	// blocked by O(members x channels) DB checks.
	go s.broadcastVoice(msg.SpaceID, client.UserID)
}

func (s *RealtimeService) leaveVoice(client *RealtimeClient) {
	s.Mu.Lock()
	spaceID := client.voiceSpaceID
	client.voiceSpaceID, client.voiceChannelID = "", ""
	s.Mu.Unlock()
	if spaceID != "" && s.database != nil {
		go s.broadcastVoice(spaceID, client.UserID)
	}
}

func (s *RealtimeService) localVoiceChannelsLocked(spaceID string) map[string][]string {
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
	for _, remoteChannels := range s.remoteVoice[spaceID] {
		for channelID, users := range remoteChannels {
			if seen[channelID] == nil {
				seen[channelID] = map[string]bool{}
			}
			for _, userID := range users {
				if userID != "" {
					seen[channelID][userID] = true
				}
			}
		}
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
	if s == nil {
		return
	}
	s.Mu.RLock()
	localChannels := s.localVoiceChannelsLocked(spaceID)
	s.Mu.RUnlock()
	s.publishFanout(realtimeFanout{
		Type:     realtimeFanoutVoice,
		SpaceID:  spaceID,
		UserID:   actorUserID,
		Channels: localChannels,
	})
	s.broadcastVoiceLocal(spaceID, actorUserID)
}

func (s *RealtimeService) broadcastVoiceLocal(spaceID, actorUserID string) {
	if s == nil || s.database == nil || spaceID == "" {
		return
	}
	s.Mu.RLock()
	empty := len(s.clients) == 0
	s.Mu.RUnlock()
	if empty {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var memberIDs []string
	if actorUserID != "" {
		if members, err := s.database.SpaceMembers(ctx, actorUserID, spaceID); err == nil {
			memberIDs = make([]string, 0, len(members))
			for _, member := range members {
				memberIDs = append(memberIDs, member.UserID)
			}
		}
	}
	if len(memberIDs) == 0 {
		ids, err := s.database.ActiveSpaceMemberIDs(ctx, spaceID)
		if err != nil {
			return
		}
		memberIDs = ids
	}
	s.Mu.RLock()
	channels := s.voiceChannelsLocked(spaceID)
	connected := make([]string, 0, len(memberIDs))
	actorConnected := false
	for _, userID := range memberIDs {
		if s.appConnectedLocked(userID) {
			if userID == actorUserID {
				actorConnected = true
			} else {
				connected = append(connected, userID)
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

func (s *RealtimeService) applyRemoteVoice(origin, spaceID, actorUserID string, channels map[string][]string) {
	if s == nil || origin == "" || !voiceIDPattern.MatchString(spaceID) {
		return
	}
	cleaned := map[string][]string{}
	for channelID, users := range channels {
		if !voiceIDPattern.MatchString(channelID) || len(users) == 0 {
			continue
		}
		copied := make([]string, 0, len(users))
		for _, userID := range users {
			if userID != "" {
				copied = append(copied, userID)
			}
		}
		if len(copied) > 0 {
			cleaned[channelID] = copied
		}
	}
	s.Mu.Lock()
	if s.remoteVoice == nil {
		s.remoteVoice = map[string]map[string]map[string][]string{}
	}
	if len(cleaned) == 0 {
		if byOrigin := s.remoteVoice[spaceID]; byOrigin != nil {
			delete(byOrigin, origin)
			if len(byOrigin) == 0 {
				delete(s.remoteVoice, spaceID)
			}
		}
	} else {
		if s.remoteVoice[spaceID] == nil {
			s.remoteVoice[spaceID] = map[string]map[string][]string{}
		}
		s.remoteVoice[spaceID][origin] = cleaned
	}
	s.Mu.Unlock()
	go s.broadcastVoiceLocal(spaceID, actorUserID)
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

func (s *RealtimeService) clearRemoteVoiceLocked(spaceID, channelID string, gone map[string]bool) bool {
	byOrigin := s.remoteVoice[spaceID]
	if len(byOrigin) == 0 {
		return false
	}
	changed := false
	for origin, channels := range byOrigin {
		for ch, users := range channels {
			if channelID != "" && ch != channelID {
				continue
			}
			if len(gone) == 0 {
				delete(channels, ch)
				changed = true
				continue
			}
			kept := users[:0]
			for _, id := range users {
				if gone[id] {
					changed = true
					continue
				}
				kept = append(kept, id)
			}
			if len(kept) == 0 {
				delete(channels, ch)
			} else {
				channels[ch] = kept
			}
		}
		if len(channels) == 0 {
			delete(byOrigin, origin)
		}
	}
	if len(byOrigin) == 0 {
		delete(s.remoteVoice, spaceID)
	}
	return changed
}

func (s *RealtimeService) applyVoiceClear(spaceID, channelID, userID string, userIDs []string) (bool, string) {
	gone := map[string]bool{}
	if userID != "" {
		gone[userID] = true
	}
	for _, id := range userIDs {
		if id != "" {
			gone[id] = true
		}
	}
	s.Mu.Lock()
	changed := false
	actor := ""
	fallbackActor := ""
	for client := range s.clients {
		matchesSpace := client.voiceSpaceID == spaceID
		matchesChannel := channelID == "" || client.voiceChannelID == channelID
		matchesUser := len(gone) == 0 || gone[client.UserID]
		if matchesSpace && matchesChannel && matchesUser {
			client.voiceSpaceID, client.voiceChannelID = "", ""
			changed = true
			if actor == "" && (len(gone) == 0 || !gone[client.UserID]) {
				actor = client.UserID
			}
		}
		if !gone[client.UserID] {
			if actor == "" && (client.voiceSpaceID == spaceID || client.viewingSpaceID == spaceID) {
				actor = client.UserID
			} else if fallbackActor == "" {
				fallbackActor = client.UserID
			}
		}
	}
	if s.clearRemoteVoiceLocked(spaceID, channelID, gone) {
		changed = true
	}
	s.Mu.Unlock()
	if actor == "" {
		actor = fallbackActor
	}
	return changed, actor
}

func (s *RealtimeService) applyRemoteVoiceClear(spaceID, channelID, userID string, userIDs []string) {
	if s == nil || !voiceIDPattern.MatchString(spaceID) {
		return
	}
	if channelID != "" && !voiceIDPattern.MatchString(channelID) {
		return
	}
	changed, actor := s.applyVoiceClear(spaceID, channelID, userID, userIDs)
	if changed {
		go s.broadcastVoiceLocal(spaceID, actor)
	}
}

func (s *RealtimeService) clearVoiceFor(spaceID string, userIDs []string) {
	if s == nil || spaceID == "" || len(userIDs) == 0 {
		return
	}
	changed, actor := s.applyVoiceClear(spaceID, "", "", userIDs)
	s.publishVoiceClearUsers(spaceID, userIDs)
	if changed {
		go s.broadcastVoiceLocal(spaceID, actor)
	}
}

func (s *RealtimeService) clearVoiceInChannel(spaceID, channelID, userID string) {
	if s == nil || spaceID == "" || channelID == "" || userID == "" {
		return
	}
	changed, actor := s.applyVoiceClear(spaceID, channelID, userID, nil)
	s.publishFanout(realtimeFanout{
		Type:      realtimeFanoutVoiceClear,
		SpaceID:   spaceID,
		ChannelID: channelID,
		UserID:    userID,
	})
	if changed {
		go s.broadcastVoiceLocal(spaceID, actor)
	}
}

func (s *RealtimeService) clearVoiceChannel(spaceID, channelID string) {
	if s == nil || spaceID == "" || channelID == "" {
		return
	}
	changed, actor := s.applyVoiceClear(spaceID, channelID, "", nil)
	s.publishFanout(realtimeFanout{
		Type:      realtimeFanoutVoiceClear,
		SpaceID:   spaceID,
		ChannelID: channelID,
	})
	if changed {
		go s.broadcastVoiceLocal(spaceID, actor)
	}
}
