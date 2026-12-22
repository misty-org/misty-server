package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) SpaceTaskExecutions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		taskID := chi.URLParam(r, "taskID")
		if r.Method == http.MethodGet {
			items, err := s.database.ListTaskExecutions(r.Context(), spaceID, taskID)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"executions": items})
			return
		}
		var body struct {
			ID               string `json:"id"`
			AgentID          string `json:"agent_id"`
			AgentDisplayName string `json:"agent_display_name"`
			Status           string `json:"status"`
			ProgressSummary  string `json:"progress_summary"`
			CompletionPolicy string `json:"completion_policy"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		created, err := s.database.CreateTaskExecution(r.Context(), spaceID, taskID, userID, db.UpsertTaskExecutionInput{
			ID:               body.ID,
			AgentID:          body.AgentID,
			AgentDisplayName: body.AgentDisplayName,
			Status:           body.Status,
			ProgressSummary:  body.ProgressSummary,
			CompletionPolicy: body.CompletionPolicy,
		})
		if errors.Is(err, db.ErrTaskExecutionInvalid) {
			http.Error(w, "invalid task execution", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"execution": created})
	}
}

func (s *SpacesService) SpaceTaskExecution() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		taskID := chi.URLParam(r, "taskID")
		executionID := chi.URLParam(r, "executionID")
		var body struct {
			Status          string `json:"status"`
			ProgressSummary string `json:"progress_summary"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		updated, err := s.database.UpdateTaskExecution(
			r.Context(),
			spaceID,
			taskID,
			executionID,
			userID,
			body.Status,
			body.ProgressSummary,
		)
		if errors.Is(err, db.ErrTaskExecutionForbidden) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if errors.Is(err, db.ErrTaskExecutionNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, db.ErrTaskExecutionInvalid) {
			http.Error(w, "invalid task execution", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"execution": updated})
	}
}
