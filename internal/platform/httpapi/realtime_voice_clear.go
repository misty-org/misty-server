package api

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
