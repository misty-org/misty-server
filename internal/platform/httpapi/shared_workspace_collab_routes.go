package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
)

// Reactions returns aggregated emoji reactions for turns in a shared workspace (optionally filtered by ?chat_id=).
func (s *SharedWorkspaces) Reactions() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		chatID := strings.TrimSpace(c.r.URL.Query().Get("chat_id"))
		reactions, err := s.database.ListSharedTurnReactions(c.r.Context(), c.userID, c.spaceID, c.id, chatID)
		c.answer(http.StatusOK, map[string]any{"reactions": reactions}, err)
	})
}

// AddReaction adds (or toggles when body.Toggle is true) an emoji reaction on a shared workspace turn.
func (s *SharedWorkspaces) AddReaction() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			Emoji  string `json:"emoji"`
			Toggle bool   `json:"toggle"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		turnID := chi.URLParam(c.r, "turnID")
		if body.Toggle {
			reactions, added, err := s.database.ToggleSharedTurnReaction(c.r.Context(), c.userID, c.spaceID, c.id, turnID, body.Emoji)
			c.answer(http.StatusOK, map[string]any{
				"turn_id":   turnID,
				"added":     added,
				"reactions": reactions,
			}, err)
			return
		}
		reactions, err := s.database.SetSharedTurnReaction(c.r.Context(), c.userID, c.spaceID, c.id, turnID, body.Emoji, true)
		c.answer(http.StatusOK, map[string]any{
			"turn_id":   turnID,
			"added":     true,
			"reactions": reactions,
		}, err)
	})
}

// RemoveReaction removes the caller's emoji reaction from a shared workspace turn.
func (s *SharedWorkspaces) RemoveReaction() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		turnID := chi.URLParam(c.r, "turnID")
		emoji := chi.URLParam(c.r, "emoji")
		if unescaped, err := url.PathUnescape(emoji); err == nil {
			emoji = unescaped
		}
		if strings.TrimSpace(emoji) == "" {
			emoji = c.r.URL.Query().Get("emoji")
		}
		reactions, err := s.database.SetSharedTurnReaction(c.r.Context(), c.userID, c.spaceID, c.id, turnID, emoji, false)
		c.answer(http.StatusOK, map[string]any{
			"turn_id":   turnID,
			"added":     false,
			"reactions": reactions,
		}, err)
	})
}

// Typing broadcasts an ephemeral typing heartbeat to other Space members without writing to the database.
func (s *SharedWorkspaces) Typing() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			ChatID string `json:"chat_id"`
			Active bool   `json:"active"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		live, err := s.database.SharedChatTyping(c.r.Context(), c.userID, c.spaceID, c.id, body.ChatID, body.Active)
		if err != nil {
			c.answer(0, nil, err)
			return
		}
		if live != nil {
			s.realtime.tellLive(live)
		}
		c.answer(0, nil, nil)
	})
}
