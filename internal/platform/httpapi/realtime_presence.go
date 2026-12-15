package api

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *RealtimeService) HandleClientMessage(client *RealtimeClient, payload []byte) {
	if s.handleVoiceMessage(client, payload) || s.handleCoreVoiceMessage(client, payload) || s.handleAgentThreadMessage(client, payload) || s.handleHostMessage(client, payload) || s.handleDeviceReadinessMessage(client, payload) {
		return
	}
	var msg struct {
		Type           string        `json:"type"`
		SpaceID        string        `json:"space_id"`
		ConversationID string        `json:"conversation_id"`
		ThreadID       string        `json:"thread_id"`
		Active         bool          `json:"active"`
		Place          string        `json:"place"`
		ItemID         string        `json:"item_id"`
		Agents         []agentStatus `json:"agents"`
		Idle           bool          `json:"idle"`
	}
	if json.Unmarshal(payload, &msg) != nil {
		return
	}
	if msg.Type == "ping" {
		pong, _ := json.Marshal(map[string]any{"type": "pong"})
		s.deliver(client, pong)
	} else if msg.Type == "viewing" {
		s.SetViewingPlace(client, msg.SpaceID, msg.Active, msg.Place, msg.ItemID)
	} else if msg.Type == "typing" {
		s.broadcastTyping(client, msg.SpaceID, msg.ConversationID, msg.ThreadID, msg.Active)
	} else if msg.Type == "agents" {
		s.broadcastAgents(client, msg.SpaceID, msg.Agents)
	} else if msg.Type == "activity" {
		s.setIdle(client, msg.Idle)
	} else if msg.Type == "device.hello" {
		s.helloDevice(client, payload)
	}
}

func (s *RealtimeService) broadcastTyping(client *RealtimeClient, spaceID, conversationID, threadID string, active bool) {
	if spaceID == "" || len(threadID) > 128 || (threadID != "" && conversationID == "") {
		return
	}
	scopeKey := spaceID + "\x00" + conversationID + "\x00" + threadID
	s.Mu.Lock()
	if client.typingScopes == nil {
		client.typingScopes = map[string]bool{}
	}
	if active && time.Since(client.lastTypingAt) < 250*time.Millisecond {
		s.Mu.Unlock()
		return
	}
	if !active && !client.typingScopes[scopeKey] {
		s.Mu.Unlock()
		return
	}
	client.lastTypingAt = time.Now()
	if active {
		client.typingScopes[scopeKey] = true
	} else {
		delete(client.typingScopes, scopeKey)
	}
	s.Mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	recipients := map[string]bool{}
	if threadID != "" {
		readers, err := s.readersOf(threadID)
		if err != nil {
			return
		}
		reads := false
		for _, userID := range readers {
			recipients[userID] = true
			reads = reads || userID == client.UserID
		}
		if !reads {
			return
		}
	} else if conversationID == "" {
		members, err := s.database.SpaceMembers(ctx, client.UserID, spaceID)
		if err != nil {
			return
		}
		for _, member := range members {
			recipients[member.UserID] = true
		}
	} else {
		conversations, err := s.database.SpaceConversations(ctx, client.UserID, spaceID)
		if err != nil {
			return
		}
		for _, conversation := range conversations {
			if conversation.ID != conversationID {
				continue
			}
			if !slices.Contains(conversation.Permissions, "messages.write") {
				break
			}
			for _, participant := range conversation.Participants {
				if participant.Kind == "person" && participant.UserID != "" {
					recipients[participant.UserID] = true
				}
			}
			break
		}
		if len(recipients) == 0 {
			return
		}
	}
	delete(recipients, client.UserID)
	frame := map[string]any{
		"type": "typing", "space_id": spaceID, "conversation_id": conversationID,
		"user_id": client.UserID, "active": active,
	}
	if threadID != "" {
		frame["thread_id"] = threadID
	}
	payload, err := json.Marshal(frame)
	if err != nil {
		return
	}
	s.Mu.RLock()
	targets := make([]*RealtimeClient, 0)
	for userID := range recipients {
		for target := range s.clientsByUser[userID] {
			targets = append(targets, target)
		}
	}
	s.Mu.RUnlock()
	for _, target := range targets {
		s.deliver(target, payload)
	}
}

var (
	presenceAppID  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	presenceItemID = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,128}$`)
	presencePlaces = map[string]bool{
		"app": true, "channel": true, "thread": true, "hub": true, "project": true, "file": true,
	}
)

func cleanPresencePlace(place, itemID string) (string, string) {
	if !presencePlaces[place] {
		return "", ""
	}
	if place == "hub" {
		return place, ""
	}
	if place == "app" {
		if !presenceAppID.MatchString(itemID) {
			itemID = ""
		}
		return place, itemID
	}
	if !presenceItemID.MatchString(itemID) {
		itemID = ""
	}
	return place, itemID
}

func (s *RealtimeService) SetViewing(client *RealtimeClient, spaceID string, active bool) {
	s.SetViewingPlace(client, spaceID, active, "", "")
}

func (s *RealtimeService) SetViewingPlace(client *RealtimeClient, spaceID string, active bool, place, itemID string) {
	if spaceID != "" {
		_, err := s.database.SpaceByID(context.Background(), client.UserID, spaceID)
		if err != nil {
			spaceID = ""
		}
	}
	place, itemID = cleanPresencePlace(place, itemID)
	if spaceID == "" {
		place, itemID = "", ""
	}

	s.Mu.Lock()
	previous := client.viewingSpaceID
	if previous == spaceID && client.active == active && client.place == place && client.itemID == itemID {
		s.Mu.Unlock()
		return
	}
	spaceChanged := previous != spaceID
	if spaceChanged && previous != "" {
		s.removeViewerLocked(previous, client)
	}
	if spaceID != "" {
		if s.Viewers[spaceID] == nil {
			s.Viewers[spaceID] = map[*RealtimeClient]struct{}{}
		}
		s.Viewers[spaceID][client] = struct{}{}
	}
	client.viewingSpaceID = spaceID
	client.active = active
	if client.place != place || client.itemID != itemID {
		client.placeAt = time.Now()
	}
	client.place = place
	client.itemID = itemID
	s.Mu.Unlock()

	if spaceChanged && previous != "" {
		s.broadcastPresence(previous)
	}
	if spaceID != "" {
		s.broadcastPresence(spaceID)
	}
}

type PresenceViewer struct {
	UserID string `json:"user_id"`
	Active bool   `json:"active"`
	Place  string `json:"place,omitempty"`
	ItemID string `json:"item_id,omitempty"`
}

func presenceThreadID(itemID string) string {
	if idx := strings.LastIndex(itemID, "/"); idx >= 0 && idx+1 < len(itemID) {
		return itemID[idx+1:]
	}
	return itemID
}

func presenceItemRoot(itemID string) string {
	if idx := strings.Index(itemID, "/"); idx > 0 {
		return itemID[:idx]
	}
	return itemID
}

func (s *RealtimeService) broadcastPresence(spaceID string) {
	s.Mu.RLock()
	viewers := s.Viewers[spaceID]
	targets := make([]*RealtimeClient, 0, len(viewers))
	activeByUser := map[string]bool{}
	placeByUser := map[string]*RealtimeClient{}
	for client := range viewers {
		targets = append(targets, client)
		activeByUser[client.UserID] = activeByUser[client.UserID] || client.active
		if latest := placeByUser[client.UserID]; latest == nil || client.placeAt.After(latest.placeAt) {
			placeByUser[client.UserID] = client
		}
	}
	places := map[string][2]string{}
	for userID, client := range placeByUser {
		places[userID] = [2]string{client.place, client.itemID}
	}
	s.Mu.RUnlock()

	userIDs := make([]string, 0, len(activeByUser))
	for userID := range activeByUser {
		userIDs = append(userIDs, userID)
	}
	sort.Strings(userIDs)
	presenceViewers := make([]PresenceViewer, 0, len(userIDs))
	for _, userID := range userIDs {
		place := places[userID]
		presenceViewers = append(presenceViewers, PresenceViewer{
			UserID: userID,
			Active: activeByUser[userID],
			Place:  place[0],
			ItemID: place[1],
		})
	}

	threadReaders := map[string]map[string]bool{}
	hasChannelPlace := false
	hasProjectPlace := false
	hasFilePlace := false
	for _, viewer := range presenceViewers {
		switch viewer.Place {
		case "thread":
			if viewer.ItemID != "" {
				if _, seen := threadReaders[viewer.ItemID]; !seen {
					allowed := map[string]bool{}
					bareThreadID := presenceThreadID(viewer.ItemID)
					if readers, err := s.readersOf(bareThreadID); err == nil {
						for _, uid := range readers {
							allowed[uid] = true
						}
					}
					threadReaders[viewer.ItemID] = allowed
				}
			}
		case "channel":
			if viewer.ItemID != "" {
				hasChannelPlace = true
			}
		case "project":
			if viewer.ItemID != "" {
				hasProjectPlace = true
			}
		case "file":
			if viewer.ItemID != "" {
				hasFilePlace = true
			}
		}
	}

	channelReadersByRecipient := map[string]map[string]bool{}
	projectReadersByRecipient := map[string]map[string]bool{}
	fileReadersByRecipient := map[string]map[string]bool{}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for _, client := range targets {
		if hasChannelPlace && s.database != nil {
			if _, loaded := channelReadersByRecipient[client.UserID]; !loaded {
				allowed := map[string]bool{}
				if convs, err := s.database.SpaceConversations(ctx, client.UserID, spaceID); err == nil {
					for _, conv := range convs {
						allowed[conv.ID] = true
					}
				}
				channelReadersByRecipient[client.UserID] = allowed
			}
		}
		if hasProjectPlace && s.database != nil {
			if _, loaded := projectReadersByRecipient[client.UserID]; !loaded {
				allowed := map[string]bool{}
				if projects, err := s.database.SpaceProjects(ctx, client.UserID, spaceID); err == nil {
					for _, project := range projects {
						allowed[project.ID] = true
					}
				}
				projectReadersByRecipient[client.UserID] = allowed
			}
		}
		if hasFilePlace && s.database != nil {
			if _, loaded := fileReadersByRecipient[client.UserID]; !loaded {
				allowed := map[string]bool{}
				if notes, err := s.database.AccessibleSpaceNotes(ctx, client.UserID, spaceID); err == nil {
					for _, note := range notes {
						allowed[note.ID] = true
					}
				}
				if page, err := s.database.Artifacts(ctx, client.UserID, spaceID, db.ArtifactFilter{Limit: db.MaxArtifactPage}); err == nil && page != nil {
					for _, artifact := range page.Artifacts {
						allowed[artifact.ID] = true
					}
				}
				fileReadersByRecipient[client.UserID] = allowed
			}
		}
		filtered := make([]PresenceViewer, 0, len(presenceViewers))
		for _, viewer := range presenceViewers {
			v := viewer
			if v.UserID != client.UserID {
				switch v.Place {
				case "thread":
					if v.ItemID != "" && !threadReaders[v.ItemID][client.UserID] {
						v.Place, v.ItemID = "", ""
					}
				case "channel":
					if v.ItemID != "" && !channelReadersByRecipient[client.UserID][v.ItemID] {
						v.Place, v.ItemID = "", ""
					}
				case "project":
					if v.ItemID != "" {
						allowed := projectReadersByRecipient[client.UserID]
						if !allowed[v.ItemID] && !allowed[presenceItemRoot(v.ItemID)] {
							v.Place, v.ItemID = "", ""
						}
					}
				case "file":
					if v.ItemID != "" {
						allowed := fileReadersByRecipient[client.UserID]
						if !allowed[v.ItemID] && !allowed[presenceItemRoot(v.ItemID)] {
							v.Place, v.ItemID = "", ""
						}
					}
				}
			}
			filtered = append(filtered, v)
		}
		payload, err := json.Marshal(map[string]any{
			"type":     "presence",
			"space_id": spaceID,
			"viewers":  filtered,
		})
		if err != nil {
			continue
		}
		select {
		case client.Send <- payload:
		default:
		}
	}
}
