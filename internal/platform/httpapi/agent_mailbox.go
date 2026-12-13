package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type AgentMailService struct {
	database *db.Database
}

func NewAgentMailService(database *db.Database) *AgentMailService {
	return &AgentMailService{database: database}
}

func defaultZero(value string) string {
	if value == "" {
		return "0"
	}
	return value
}

func writeProjectError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrProjectNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
		return
	}
	writeSpaceError(w, err)
}

func writeMailError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrMailRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "mail_rate_limited"})
	case errors.Is(err, db.ErrMailHops):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "mail_hops"})
	default:
		writeProjectError(w, err)
	}
}

func (s *AgentMailService) Mailbox() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if r.Method == http.MethodGet {
			since, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("since")), 10, 64)
			if err != nil || since < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
				return
			}
			messages, err := s.database.AgentMailbox(r.Context(), userID, projectID, r.URL.Query().Get("agent"), since)
			if err != nil {
				writeMailError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
			return
		}
		var body struct {
			FromAgentID string `json:"from_agent_id"`
			ToAgentID   string `json:"to_agent_id"`
			Body        string `json:"body"`
			CausedBy    *int64 `json:"caused_by"`
		}
		if err := decodeOptionalJSON(w, r, &body, 32<<10); err != nil {
			return
		}
		message, err := s.database.SendAgentMessage(r.Context(), userID, projectID, body.FromAgentID, body.ToAgentID, body.Body, body.CausedBy)
		if err != nil {
			writeMailError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, message)
	}
}

func (s *AgentMailService) MailRead() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		id, err := strconv.ParseInt(chi.URLParam(r, "messageID"), 10, 64)
		if err != nil || id < 1 {
			writeMailError(w, db.ErrSpaceInvalid)
			return
		}
		if err := s.database.MarkAgentMessageRead(r.Context(), userID, chi.URLParam(r, "projectID"), id); err != nil {
			writeMailError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *AgentMailService) AgentWake() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Allow bool `json:"allow"`
		}
		if err := decodeOptionalJSON(w, r, &body, 1024); err != nil {
			return
		}
		if err := s.database.SetAgentWake(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "agentID"), body.Allow); err != nil {
			writeMailError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
