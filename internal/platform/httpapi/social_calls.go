package api

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const callRoomCheckTimeout = 3 * time.Second

func (s *SocialService) CallConfig() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticatedUser(w, r, s.database); !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "agent_text": callAgentEnabled(), "max_people": maxVoicePeople, "url": s.liveKitURL})
	}
}

func (s *SocialService) CallToken() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		room, err := url.PathUnescape(chi.URLParam(r, "room"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_room"})
			return
		}
		grant, err := s.database.CallGrant(r.Context(), userID, room)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if !grant.Join {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
			return
		}
		allowance, err := s.database.CallAllowanceFor(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if !allowance.Allowed {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "call_limit_reached"})
			return
		}
		if s.realtime != nil && s.realtime.VoiceRoomFull(room, userID) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "room_full"})
			return
		}
		checking, cancel := context.WithTimeout(r.Context(), callRoomCheckTimeout)
		full, err := callAdmin().prepareCallRoom(checking, room, userID, maxVoicePeople)
		cancel()
		if err != nil {
			log.Printf("calls: prepare room before a token: %v", err)
		}
		if full {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "room_full"})
			return
		}
		grant, err = s.database.CallGrant(r.Context(), userID, room)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if !grant.Join {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
			return
		}
		sources := callPublishSources(grant)
		video := map[string]any{
			"room": room, "roomJoin": true, "canPublish": len(sources) > 0, "canSubscribe": true, "canPublishData": true,
			"canUpdateOwnMetadata": true,
		}
		if len(sources) > 0 {
			video["canPublishSources"] = sources
		}
		now := time.Now()
		claims := jwt.MapClaims{
			"iss":   s.liveKitKey,
			"sub":   userID,
			"nbf":   now.Add(-10 * time.Second).Unix(),
			"exp":   now.Add(10 * time.Minute).Unix(),
			"video": video,
		}
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.liveKitSecret))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		out := map[string]any{"token": token, "url": s.liveKitURL, "room": room}
		if allowance.MaxVideoHeight != nil {
			out["max_video_height"] = *allowance.MaxVideoHeight
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func callPublishSources(grant db.CallGrant) []string {
	sources := []string{}
	if grant.Speak {
		sources = append(sources, "microphone")
	}
	if grant.Video {
		sources = append(sources, "camera")
	}
	if grant.Screen {
		sources = append(sources, "screen_share", "screen_share_audio")
	}
	return sources
}
