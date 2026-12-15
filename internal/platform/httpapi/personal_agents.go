package api

import (
	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"net/http"
)

func (s *AgentThreadService) PersonalAgents() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			items, err := s.database.PersonalAgents(r.Context(), at.userID)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"agents": items})
			return
		}
		var in db.PersonalAgentInput
		if err := decodeJSONUpTo(w, r, &in, agentMessageBodyLimit); err != nil {
			return
		}
		a, err := s.database.SavePersonalAgent(r.Context(), at.userID, chi.URLParam(r, "agentID"), in)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			status = http.StatusCreated
		}
		writeJSON(w, status, a)
	}
}

func (s *AgentThreadService) Publications() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			id := chi.URLParam(r, "publicationID")
			items, err := s.database.AgentPublications(r.Context(), at.userID, id)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			if id != "" {
				writeJSON(w, http.StatusOK, items[0])
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"publications": items})
			return
		}
		var in db.PublishAgentInput
		if err := decodeJSONUpTo(w, r, &in, agentMessageBodyLimit); err != nil {
			return
		}
		a, err := s.database.PublishAgent(r.Context(), at.userID, chi.URLParam(r, "agentID"), in)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, a)
	}
}

func (s *AgentThreadService) Installations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			items, err := s.database.AgentInstallations(r.Context(), at.userID, at.spaceID)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"installations": items})
			return
		}
		var in db.InstallAgentInput
		if err := decodeJSONUpTo(w, r, &in, 4096); err != nil {
			return
		}
		id := chi.URLParam(r, "installationID")
		item, err := s.database.InstallAgent(r.Context(), at.userID, at.spaceID, id, in)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		status := http.StatusOK
		if id == "" {
			status = http.StatusCreated
		}
		writeJSON(w, status, item)
	}
}
