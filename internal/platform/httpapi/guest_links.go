package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeGuestLinkError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrGuestLinksDisabled):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "guest_links_disabled", "message": "Guest links are disabled for this Space."})
	case errors.Is(err, db.ErrGuestLinkNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "guest_link_not_found"})
	case errors.Is(err, db.ErrGuestLinkExpired):
		writeJSON(w, http.StatusGone, map[string]string{"code": "guest_link_expired"})
	case errors.Is(err, db.ErrGuestLinkExhausted):
		writeJSON(w, http.StatusGone, map[string]string{"code": "guest_link_exhausted"})
	case errors.Is(err, db.ErrGuestLinkReadOnly):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "guest_link_read_only"})
	default:
		writeAgentThreadError(w, err)
	}
}

func (s *SpacesService) SpaceGuestLinkSettings() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodGet {
			enabled, err := s.database.SpaceGuestLinksEnabled(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled})
			return
		}
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if err := s.database.SetSpaceGuestLinksEnabled(r.Context(), userID, spaceID, body.Enabled); err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": body.Enabled})
	}
}

func (s *AgentThreadService) GuestLinks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			links, err := s.database.ListSpaceGuestLinks(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, r.URL.Query().Get("browser_view") == "1")
			if err != nil {
				writeGuestLinkError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"links": links, "browser_view": r.URL.Query().Get("browser_view") == "1"})
			return
		}
		var body struct {
			BrowserView   bool   `json:"browser_view"`
			Label         string `json:"label"`
			Scope         string `json:"scope"`
			ExpiresInSecs *int64 `json:"expires_in_seconds"`
			MaxUses       *int   `json:"max_uses"`
		}
		if decodeJSONUpTo(w, r, &body, agentThreadBodyLimit) != nil {
			return
		}
		var expiresAt *time.Time
		if body.ExpiresInSecs != nil {
			if *body.ExpiresInSecs <= 0 || *body.ExpiresInSecs > 365*24*3600 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
				return
			}
			t := time.Now().Add(time.Duration(*body.ExpiresInSecs) * time.Second)
			expiresAt = &t
		}
		link, rawToken, err := s.database.CreateSpaceGuestLink(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, db.SpaceGuestLinkCreateInput{BrowserView: body.BrowserView,
			Label:     body.Label,
			Scope:     body.Scope,
			ExpiresAt: expiresAt,
			MaxUses:   body.MaxUses,
		})
		if err != nil {
			writeGuestLinkError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{"link": link, "token": rawToken})
	}
}

func (s *AgentThreadService) GuestLinkItem() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		linkID := chi.URLParam(r, "linkID")
		if err := s.database.RevokeSpaceGuestLink(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, linkID); err != nil {
			writeGuestLinkError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func PublicGuestThread(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimSpace(chi.URLParam(r, "token"))
		if token == "" {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "guest_link_not_found"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			limit, _ := strconv.Atoi(defaultZero(r.URL.Query().Get("limit")))
			view, err := database.ResolveGuestThreadLink(r.Context(), token, limit)
			if err != nil {
				writeGuestLinkError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, view)
			return
		}
		var body struct {
			GuestName string `json:"guest_name"`
			Text      string `json:"text"`
		}
		if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
			return
		}
		msg, err := database.PostGuestThreadComment(r.Context(), token, body.GuestName, body.Text)
		if err != nil {
			writeGuestLinkError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
	}
}
