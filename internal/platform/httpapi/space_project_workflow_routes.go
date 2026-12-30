package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) SpaceProjectWorkflows() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		workflows, err := s.database.SpaceProjectWorkflows(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"))
		return map[string]any{"workflows": workflows}, err
	})
}

func (s *SpacesService) SpaceProjectWorkflow() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return s.database.SpaceProjectWorkflow(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"), chi.URLParam(r, "workflowID"))
	})
}

func (s *SpacesService) CreateSpaceProjectWorkflow() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusCreated, func(r *http.Request, userID, spaceID string, input db.SpaceProjectWorkflowInput) (any, error) {
		return s.database.CreateSpaceProjectWorkflow(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"), input)
	})
}

func (s *SpacesService) UpdateSpaceProjectWorkflow() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceProjectWorkflowInput) (any, error) {
		return s.database.UpdateSpaceProjectWorkflow(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"), chi.URLParam(r, "workflowID"), input)
	})
}

func (s *SpacesService) DeleteSpaceProjectWorkflow() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.DeleteSpaceProjectWorkflow(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"), chi.URLParam(r, "workflowID"))
	})
}
