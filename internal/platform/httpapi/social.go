package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type SocialService struct {
	database                              *db.Database
	realtime                              *RealtimeService
	liveKitURL, liveKitKey, liveKitSecret string
}

func NewSocialService(database *db.Database, realtime *RealtimeService) *SocialService {
	return &SocialService{
		database:      database,
		realtime:      realtime,
		liveKitURL:    strings.TrimSpace(config.Getenv("LIVEKIT_URL")),
		liveKitKey:    strings.TrimSpace(config.Getenv("LIVEKIT_API_KEY")),
		liveKitSecret: strings.TrimSpace(config.Getenv("LIVEKIT_API_SECRET")),
	}
}

func (s *SocialService) Blocked() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		people, err := s.database.Blocked(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"blocked": people})
	}
}

func (s *SocialService) Block() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		otherID := chi.URLParam(r, "userID")
		var err error
		if r.Method == http.MethodDelete {
			err = s.database.Unblock(r.Context(), userID, otherID)
		} else {
			err = s.database.Block(r.Context(), userID, otherID)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if r.Method != http.MethodDelete {
			s.endDirectCallsBetween(r, userID, otherID)
		}
		s.publishStatus(userID)
		s.publishStatus(otherID)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SocialService) Status() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			chosen, err := s.database.ChosenStatuses(r.Context(), []string{userID})
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, chosen[userID])
			return
		}
		var body db.ChosenStatus
		if decodeJSON(w, r, &body) != nil {
			return
		}
		var fields []string
		for _, field := range strings.Split(r.URL.Query().Get("fields"), ",") {
			if field = strings.TrimSpace(field); field != "" {
				fields = append(fields, field)
			}
		}
		saved, err := s.database.SetChosenStatusFields(r.Context(), userID, body, fields)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		s.publishStatus(userID)
		s.publishOwnStatus(userID, saved)
		writeJSON(w, http.StatusOK, saved)
	}
}

func (s *SocialService) Statuses() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		audience, err := s.database.StatusAudience(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if s.realtime == nil {
			writeJSON(w, http.StatusOK, map[string]any{"statuses": []AccountStatus{}})
			return
		}
		statuses, err := s.realtime.Statuses(r.Context(), audience)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"statuses": statuses})
	}
}

func (s *SocialService) Notices() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if noticeID := chi.URLParam(r, "noticeID"); noticeID != "" {
			if err := s.database.MarkAccountNoticeSeen(r.Context(), userID, noticeID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		notices, err := s.database.AccountNotices(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"notices": notices})
	}
}

func (s *SocialService) endDirectCallsBetween(r *http.Request, userID, otherID string) {
	directs, err := s.database.DirectChatsBetween(r.Context(), userID, otherID)
	if err != nil {
		return
	}
	for _, direct := range directs {
		endVoiceChannelCall(r.Context(), direct.SpaceID, direct.ConversationID)
	}
}

func (s *SocialService) publishStatus(userID string) {
	if s.realtime != nil {
		go s.realtime.PublishStatus(userID)
	}
}

func (s *SocialService) publishOwnStatus(userID string, status *db.ChosenStatus) {
	if s.realtime == nil || status == nil {
		return
	}
	payload, err := json.Marshal(map[string]any{"type": "status.mine", "status": status})
	if err != nil {
		return
	}
	s.realtime.SendToUsers([]string{userID}, payload)
}
