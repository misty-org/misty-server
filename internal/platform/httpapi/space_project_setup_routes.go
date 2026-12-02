package api

import (
	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"net/http"
)

func (s *SpacesService) SpaceProjectSetups() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		setups, err := s.database.SpaceProjectSetups(r.Context(), userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"setups": setups})
	}
}

func (s *SpacesService) SpaceProjectSetup() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input db.SpaceProjectSetupInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		setup, err := s.database.UpdateSpaceProjectSetup(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID"), input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, setup)
	}
}

func (s *SpacesService) SpaceTaskTime() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskTimeInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.LogSpaceTaskTime(r.Context(), userID, spaceID, taskID, input)
		})
	}
}

func (s *SpacesService) SpaceTaskTimeEntry() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskTimeInput
		remove := r.Method == http.MethodDelete
		if !remove {
			if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
				return
			}
		}
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.UpdateSpaceTaskTime(r.Context(), userID, spaceID, taskID, chi.URLParam(r, "entryID"), input, remove)
		})
	}
}

func (s *SpacesService) SpaceProjectIssues() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, projectID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID")
		if r.Method == http.MethodPut {
			var input struct {
				Links []db.SpaceTaskIssue `json:"links"`
			}
			if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
				return
			}
			if err := s.database.SaveSpaceTaskIssues(r.Context(), userID, spaceID, projectID, input.Links); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		links, err := s.database.SpaceTaskIssues(r.Context(), userID, spaceID, projectID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"links": links})
	}
}

func (s *SpacesService) SpaceTaskSearch() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		hits, err := s.database.SearchSpaceTasks(r.Context(), userID, chi.URLParam(r, "spaceID"), r.URL.Query().Get("q"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
	}
}

func (s *SpacesService) SpaceTaskFeed() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		query := r.URL.Query()
		items, err := s.database.SpaceTaskFeed(r.Context(), userID, chi.URLParam(r, "spaceID"), query.Get("scope") == "mine", query.Get("mention"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func (s *SpacesService) GuardTaskContent(kind, param string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.RequireTaskContentVisible(r.Context(), userID, chi.URLParam(r, "spaceID"), kind, chi.URLParam(r, param)); err != nil {
			writeSpaceError(w, err)
			return
		}
		next(w, r)
	}
}

func (s *SpacesService) SpaceProjectMove() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input struct {
			SpaceID string `json:"space_id"`
		}
		if err := decodeJSONUpTo(w, r, &input, 4096); err != nil {
			return
		}
		project, err := s.database.MoveSpaceProject(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID"), input.SpaceID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, project)
	}
}

func (s *SpacesService) SpaceProjectOrder() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input struct {
			ProjectIDs []string `json:"project_ids"`
		}
		if err := decodeJSONUpTo(w, r, &input, 64<<10); err != nil {
			return
		}
		if err := s.database.ReorderSpaceProjects(r.Context(), userID, chi.URLParam(r, "spaceID"), input.ProjectIDs); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
