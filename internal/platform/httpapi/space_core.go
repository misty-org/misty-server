package api

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) SpaceCoreMemories() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodGet {
			items, err := s.database.ListSpaceCoreMemories(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"memories": items})
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Title    string `json:"title"`
			Content  string `json:"content"`
			Category string `json:"category"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.CreateSpaceCoreMemory(r.Context(), userID, spaceID, body.Title, body.Content, body.Category)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, item)
	}
}

func (s *SpacesService) SpaceCoreMemory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if err := s.database.DeleteSpaceCoreMemory(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "memoryID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SpaceCoreMessages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodGet {
			items, err := s.database.ListSpaceCoreMessages(r.Context(), userID, spaceID, 40)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": items})
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Content string          `json:"content"`
			Meta    json.RawMessage `json:"meta,omitempty"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		message, err := s.database.CreateSpaceCoreMessage(r.Context(), userID, spaceID, "user", body.Content, body.Meta)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": message})
	}
}

func (s *SpacesService) SpaceCoreReplies() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Content string          `json:"content"`
			Meta    json.RawMessage `json:"meta,omitempty"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		reply, err := s.database.CreateSpaceCoreMessage(r.Context(), userID, spaceID, "assistant", body.Content, body.Meta)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if taskID, report, ok := coreReport(body.Meta); ok {
			if err := s.database.PostSpaceCoreReport(r.Context(), userID, spaceID, taskID, reply.Content, report); err != nil {
				log.Printf("core: task report in Hub's chat: %v", err)
			}
		}
		writeJSON(w, http.StatusCreated, map[string]any{"reply": reply})
	}
}

func coreReport(meta json.RawMessage) (string, json.RawMessage, bool) {
	var parsed struct {
		Report json.RawMessage `json:"report"`
	}
	if len(meta) == 0 || json.Unmarshal(meta, &parsed) != nil || len(parsed.Report) == 0 {
		return "", nil, false
	}
	var report struct {
		TaskID string `json:"taskId"`
	}
	if json.Unmarshal(parsed.Report, &report) != nil || report.TaskID == "" {
		return "", nil, false
	}
	return report.TaskID, parsed.Report, true
}
