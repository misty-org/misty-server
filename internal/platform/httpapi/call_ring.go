package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type activeCallRing struct {
	id             string
	spaceID        string
	conversationID string
	audience       string
	callerID       string
	callerName     string
	recipients     map[string]bool
	declined       map[string]bool
	answered       bool
	timer          *time.Timer
}

var callRingRegistry = struct {
	mu    sync.Mutex
	rings map[string]*activeCallRing
}{
	rings: map[string]*activeCallRing{},
}

func (s *SpacesService) StartCallRing(realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		var body struct {
			Video bool `json:"video"`
		}
		_ = decodeJSONBody(w, r, &body)

		grant, err := s.database.CallGrant(r.Context(), userID, voiceRoom(spaceID, conversationID))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if !grant.Join {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
			return
		}

		info, err := s.database.CallRingTargets(r.Context(), userID, spaceID, conversationID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if info.Audience != db.ChannelAudienceDirect && info.Audience != db.ChannelAudienceGroup {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}

		ringID := "ring_" + uuid.NewString()
		recips := map[string]bool{}
		for _, id := range info.RecipientUserIDs {
			recips[id] = true
		}

		ring := &activeCallRing{
			id:             ringID,
			spaceID:        spaceID,
			conversationID: conversationID,
			audience:       info.Audience,
			callerID:       userID,
			callerName:     info.CallerName,
			recipients:     recips,
			declined:       map[string]bool{},
		}

		ring.timer = time.AfterFunc(45*time.Second, func() {
			callRingRegistry.mu.Lock()
			cur, exists := callRingRegistry.rings[ringID]
			if !exists || cur.answered {
				callRingRegistry.mu.Unlock()
				return
			}
			delete(callRingRegistry.rings, ringID)
			allUsers := ringUserIDs(cur)
			callRingRegistry.mu.Unlock()

			broadcastRingEvent(realtime, allUsers, map[string]any{
				"type":            "call.ring_ended",
				"ring_id":         ringID,
				"space_id":        spaceID,
				"conversation_id": conversationID,
				"reason":          "missed",
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.database.RecordCallSystemMessage(ctx, spaceID, conversationID, userID, "call_missed", "Missed call from "+info.CallerName)
		})

		callRingRegistry.mu.Lock()
		callRingRegistry.rings[ringID] = ring
		callRingRegistry.mu.Unlock()

		broadcastRingEvent(realtime, info.RecipientUserIDs, map[string]any{
			"type":              "call.ring",
			"ring_id":           ringID,
			"space_id":          spaceID,
			"conversation_id":   conversationID,
			"conversation_name": info.ConversationName,
			"group":             info.Audience == db.ChannelAudienceGroup,
			"caller_user_id":    userID,
			"caller_name":       info.CallerName,
			"video":             body.Video,
		})

		writeJSON(w, http.StatusOK, map[string]any{
			"ring_id":    ringID,
			"recipients": info.RecipientUserIDs,
		})
	}
}

func (s *SpacesService) RespondCallRing(realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		ringID := chi.URLParam(r, "ringID")
		var body struct {
			Action string `json:"action"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		if body.Action != "answer" && body.Action != "decline" && body.Action != "cancel" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}

		callRingRegistry.mu.Lock()
		ring, exists := callRingRegistry.rings[ringID]
		if !exists || ring.spaceID != spaceID || ring.conversationID != conversationID {
			callRingRegistry.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		isCaller := ring.callerID == userID
		isRecipient := ring.recipients[userID]
		if !isCaller && !isRecipient {
			callRingRegistry.mu.Unlock()
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
			return
		}

		stopAll := false
		recordMissed := false
		notifyTargets := []string{}
		switch body.Action {
		case "cancel":
			if !isCaller {
				callRingRegistry.mu.Unlock()
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
				return
			}
			stopAll = true
			notifyTargets = ringUserIDs(ring)
		case "answer":
			if !isRecipient {
				callRingRegistry.mu.Unlock()
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
				return
			}
			ring.answered = true
			stopAll = true
			notifyTargets = ringUserIDs(ring)
		case "decline":
			if !isRecipient {
				callRingRegistry.mu.Unlock()
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
				return
			}
			ring.declined[userID] = true
			notifyTargets = []string{userID}
			if len(ring.declined) >= len(ring.recipients) {
				stopAll = true
				recordMissed = true
				notifyTargets = ringUserIDs(ring)
			}
		}

		callerID := ring.callerID
		callerName := ring.callerName
		if stopAll {
			if ring.timer != nil {
				ring.timer.Stop()
			}
			delete(callRingRegistry.rings, ringID)
		}
		callRingRegistry.mu.Unlock()

		broadcastRingEvent(realtime, notifyTargets, map[string]any{
			"type":            "call.ring_ended",
			"ring_id":         ringID,
			"space_id":        spaceID,
			"conversation_id": conversationID,
			"reason":          body.Action,
			"actor_user_id":   userID,
		})
		if recordMissed {
			_ = s.database.RecordCallSystemMessage(r.Context(), spaceID, conversationID, callerID, "call_missed", "Missed call from "+callerName)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func ringUserIDs(ring *activeCallRing) []string {
	out := make([]string, 0, len(ring.recipients)+1)
	out = append(out, ring.callerID)
	for id := range ring.recipients {
		out = append(out, id)
	}
	return out
}

func broadcastRingEvent(realtime *RealtimeService, userIDs []string, msg map[string]any) {
	if realtime == nil || len(userIDs) == 0 {
		return
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	realtime.SendToUsers(userIDs, raw)
	realtime.publishFanoutToUsers(realtimeFanoutStatus, userIDs, raw)
}

var _ = sql.ErrNoRows
