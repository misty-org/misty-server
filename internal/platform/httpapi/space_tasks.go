package api

import (
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"net/http"
	"strconv"
)

func (s *SpacesService) SpaceTeams() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodPost {
			var input db.SpaceTeamInput
			if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
				return
			}
			team, err := s.database.CreateSpaceTeam(r.Context(), userID, spaceID, input)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, team)
			return
		}
		teams, err := s.database.SpaceTeams(r.Context(), userID, spaceID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"teams": teams})
	}
}

func (s *SpacesService) SpaceTeam() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, teamID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "teamID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteSpaceTeam(r.Context(), userID, spaceID, teamID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input db.SpaceTeamInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		team, err := s.database.UpdateSpaceTeam(r.Context(), userID, spaceID, teamID, input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, team)
	}
}

func (s *SpacesService) SpaceTasks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodPost {
			var input db.SpaceTaskInput
			if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
				return
			}
			task, err := s.database.CreateSpaceTask(r.Context(), userID, spaceID, input)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			tellTask(r.Context(), s.database, userID, task)
			writeJSON(w, http.StatusCreated, task)
			return
		}
		query := r.URL.Query()
		limit := 0
		if raw := query.Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 {
				writeSpaceError(w, db.ErrSpaceInvalid)
				return
			}
			limit = parsed
		}
		page, err := s.database.SpaceTasks(r.Context(), userID, spaceID, db.SpaceTaskQuery{
			TeamID:    query.Get("team"),
			ProjectID: query.Get("project"),
			CycleID:   query.Get("cycle"),
			Closed:    query.Get("scope") == "closed",
			Archived:  query.Get("scope") == "archived",
			Before:    query.Get("before"),
			Limit:     limit,
		})
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}

func (s *SpacesService) SpaceTask() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, taskID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "taskID")
		switch r.Method {
		case http.MethodGet:
			detail, err := s.database.SpaceTaskDetail(r.Context(), userID, spaceID, taskID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, detail)
		case http.MethodDelete:
			if err := s.database.DeleteSpaceTask(r.Context(), userID, spaceID, taskID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			var input db.SpaceTaskInput
			if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
				return
			}
			task, err := s.database.UpdateSpaceTask(r.Context(), userID, spaceID, taskID, input)
			if errors.Is(err, db.ErrTaskNeedsPriority) {
				writeJSON(w, http.StatusConflict, map[string]string{"code": "priority_required"})
				return
			}
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			if input.AssigneeUserID != nil {
				tellTask(r.Context(), s.database, userID, task)
			}
			writeJSON(w, http.StatusOK, task)
		}
	}
}

func (s *SpacesService) SpaceTaskComments() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input db.SpaceTaskCommentInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		comment, err := s.database.CreateSpaceTaskComment(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "taskID"), input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		tellTaskComment(r.Context(), s.database, chi.URLParam(r, "spaceID"), comment)
		writeJSON(w, http.StatusCreated, comment)
	}
}

func (s *SpacesService) SpaceTaskComment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, commentID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "commentID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteSpaceTaskComment(r.Context(), userID, spaceID, commentID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input db.SpaceTaskCommentInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		comment, err := s.database.UpdateSpaceTaskComment(r.Context(), userID, spaceID, commentID, input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, comment)
	}
}

func (s *SpacesService) SpaceTaskLabels() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodPost {
			var input db.SpaceTaskLabelInput
			if err := decodeJSON(w, r, &input); err != nil {
				return
			}
			label, err := s.database.CreateSpaceTaskLabel(r.Context(), userID, spaceID, input)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, label)
			return
		}
		labels, err := s.database.SpaceTaskLabels(r.Context(), userID, spaceID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"labels": labels})
	}
}

func (s *SpacesService) SpaceTaskLabel() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, labelID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "labelID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteSpaceTaskLabel(r.Context(), userID, spaceID, labelID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input db.SpaceTaskLabelInput
		if err := decodeJSON(w, r, &input); err != nil {
			return
		}
		label, err := s.database.UpdateSpaceTaskLabel(r.Context(), userID, spaceID, labelID, input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, label)
	}
}

func (s *SpacesService) spaceTaskAction(w http.ResponseWriter, r *http.Request, run func(userID, spaceID, taskID string) (*db.SpaceTask, error)) {
	userID, ok := authenticatedUser(w, r, s.database)
	if !ok {
		return
	}
	task, err := run(userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "taskID"))
	if err != nil {
		writeSpaceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *SpacesService) SpaceTaskRelations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskRelationInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.AddSpaceTaskRelation(r.Context(), userID, spaceID, taskID, input)
		})
	}
}

func (s *SpacesService) SpaceTaskRelation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.RemoveSpaceTaskRelation(r.Context(), userID, spaceID, taskID, chi.URLParam(r, "relationID"))
		})
	}
}

func (s *SpacesService) SpaceTaskLinks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskLinkInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.AddSpaceTaskLink(r.Context(), userID, spaceID, taskID, input)
		})
	}
}

func (s *SpacesService) SpaceTaskLink() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.RemoveSpaceTaskLink(r.Context(), userID, spaceID, taskID, chi.URLParam(r, "linkID"))
		})
	}
}

func (s *SpacesService) SpaceTaskAttachments() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskAttachInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.AttachSpaceTaskFiles(r.Context(), userID, spaceID, taskID, input)
		})
	}
}

func (s *SpacesService) SpaceTaskAttachment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.DetachSpaceTaskFile(r.Context(), userID, spaceID, taskID, chi.URLParam(r, "attachmentID"))
		})
	}
}

func (s *SpacesService) SpaceTaskMove() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskMoveInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		s.spaceTaskAction(w, r, func(userID, spaceID, taskID string) (*db.SpaceTask, error) {
			return s.database.MoveSpaceTask(r.Context(), userID, spaceID, taskID, input)
		})
	}
}

func (s *SpacesService) SpaceTaskDuplicate() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input db.SpaceTaskDuplicateInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		task, err := s.database.DuplicateSpaceTask(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "taskID"), input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, task)
	}
}
