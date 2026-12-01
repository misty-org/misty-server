package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) SpaceProjects() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodPost {
			var input db.SpaceProjectInput
			if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
				return
			}
			project, err := s.database.CreateSpaceProject(r.Context(), userID, spaceID, input)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, project)
			return
		}
		projects, err := s.database.SpaceProjects(r.Context(), userID, spaceID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
	}
}

func (s *SpacesService) SpaceProject() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, projectID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteSpaceProject(r.Context(), userID, spaceID, projectID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input db.SpaceProjectInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		project, err := s.database.UpdateSpaceProject(r.Context(), userID, spaceID, projectID, input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, project)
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
			ProjectID: query.Get("project"),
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
			if err != nil {
				writeSpaceError(w, err)
				return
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
			return s.database.RemoveSpaceTaskRelation(r.Context(), userID, spaceID, taskID, chi.URLParam(r, "relationID"), r.URL.Query().Get("as_agent"))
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
			return s.database.RemoveSpaceTaskLink(r.Context(), userID, spaceID, taskID, chi.URLParam(r, "linkID"), r.URL.Query().Get("as_agent"))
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
