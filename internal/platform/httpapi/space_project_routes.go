package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

// taskSpaceAction runs what a signed-in person asks of one Space's tasks, and answers with what came of it. Nothing
// to say is answered with 204.
func (s *SpacesService) taskSpaceAction(status int, run func(r *http.Request, userID, spaceID string) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		out, err := run(r, userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if out == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, status, out)
	}
}

// taskSpaceChange is taskSpaceAction for a request with a body.
func taskSpaceChange[Input any](s *SpacesService, status int, run func(r *http.Request, userID, spaceID string, input Input) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input Input
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		s.taskSpaceAction(status, func(r *http.Request, userID, spaceID string) (any, error) {
			return run(r, userID, spaceID, input)
		})(w, r)
	}
}

func (s *SpacesService) SpaceProjects() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		projects, err := s.database.SpaceProjects(r.Context(), userID, spaceID)
		return map[string]any{"projects": projects}, err
	})
}

func (s *SpacesService) CreateSpaceProject() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusCreated, func(r *http.Request, userID, spaceID string, input db.SpaceProjectInput) (any, error) {
		return s.database.CreateSpaceProject(r.Context(), userID, spaceID, input)
	})
}

func (s *SpacesService) SpaceProject() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return s.database.SpaceProjectDetail(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"))
	})
}

func (s *SpacesService) UpdateSpaceProject() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceProjectInput) (any, error) {
		return s.database.UpdateSpaceProject(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"), input)
	})
}

func (s *SpacesService) DeleteSpaceProject() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.DeleteSpaceProject(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"))
	})
}

func (s *SpacesService) SpaceProjectUpdates() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		updates, err := s.database.SpaceProjectUpdates(r.Context(), userID, spaceID)
		return map[string]any{"updates": updates}, err
	})
}

func (s *SpacesService) CreateSpaceProjectUpdate() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusCreated, func(r *http.Request, userID, spaceID string, input db.SpaceProjectUpdateInput) (any, error) {
		return s.database.CreateSpaceProjectUpdate(r.Context(), userID, spaceID, chi.URLParam(r, "projectID"), input)
	})
}

func (s *SpacesService) UpdateSpaceProjectUpdate() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceProjectUpdateInput) (any, error) {
		return s.database.UpdateSpaceProjectUpdate(r.Context(), userID, spaceID, chi.URLParam(r, "updateID"), input)
	})
}

func (s *SpacesService) DeleteSpaceProjectUpdate() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.DeleteSpaceProjectUpdate(r.Context(), userID, spaceID, chi.URLParam(r, "updateID"))
	})
}

func (s *SpacesService) SpaceTaskResources() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		resources, err := s.database.SpaceTaskResources(r.Context(), userID, spaceID)
		return map[string]any{"resources": resources}, err
	})
}

func (s *SpacesService) CreateSpaceTaskResource() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusCreated, func(r *http.Request, userID, spaceID string, input db.SpaceTaskResourceInput) (any, error) {
		return s.database.CreateSpaceTaskResource(r.Context(), userID, spaceID, input)
	})
}

func (s *SpacesService) DeleteSpaceTaskResource() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.DeleteSpaceTaskResource(r.Context(), userID, spaceID, chi.URLParam(r, "resourceID"))
	})
}

func (s *SpacesService) SpaceTeamCycles() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		cycles, err := s.database.SpaceTeamCycles(r.Context(), userID, spaceID, r.URL.Query().Get("team"))
		return map[string]any{"cycles": cycles}, err
	})
}

func (s *SpacesService) UpdateSpaceTeamCycle() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceTeamCycleInput) (any, error) {
		return s.database.UpdateSpaceTeamCycle(r.Context(), userID, spaceID, chi.URLParam(r, "cycleID"), input)
	})
}

// SpaceTeamCycleDays tells how a cycle went, day by day.
func (s *SpacesService) SpaceTeamCycleDays() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		days, err := s.database.SpaceTeamCycleDays(r.Context(), userID, spaceID, chi.URLParam(r, "cycleID"))
		return map[string]any{"days": days}, err
	})
}

func (s *SpacesService) MergeSpaceTaskLabel() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceTaskLabelMergeInput) (any, error) {
		return nil, s.database.MergeSpaceTaskLabel(r.Context(), userID, spaceID, chi.URLParam(r, "labelID"), input)
	})
}

// SpaceTaskTexts lists what a task's description said before.
func (s *SpacesService) SpaceTaskTexts() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		texts, err := s.database.SpaceTaskTexts(r.Context(), userID, spaceID, chi.URLParam(r, "taskID"))
		return map[string]any{"descriptions": texts}, err
	})
}

func (s *SpacesService) SpaceTaskViews() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		views, err := s.database.SpaceTaskViews(r.Context(), userID, spaceID)
		return map[string]any{"views": views}, err
	})
}

func (s *SpacesService) CreateSpaceTaskView() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusCreated, func(r *http.Request, userID, spaceID string, input db.SpaceTaskViewInput) (any, error) {
		return s.database.CreateSpaceTaskView(r.Context(), userID, spaceID, input)
	})
}

func (s *SpacesService) UpdateSpaceTaskView() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceTaskViewInput) (any, error) {
		return s.database.UpdateSpaceTaskView(r.Context(), userID, spaceID, chi.URLParam(r, "viewID"), input)
	})
}

func (s *SpacesService) DeleteSpaceTaskView() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.DeleteSpaceTaskView(r.Context(), userID, spaceID, chi.URLParam(r, "viewID"))
	})
}

func (s *SpacesService) SpaceTaskFavorites() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		favorites, err := s.database.SpaceTaskFavorites(r.Context(), userID, spaceID)
		return map[string]any{"favorites": favorites}, err
	})
}

func (s *SpacesService) SetSpaceTaskFavorites() http.HandlerFunc {
	type list struct {
		Favorites []db.SpaceTaskFavorite `json:"favorites"`
	}
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input list) (any, error) {
		return nil, s.database.SetSpaceTaskFavorites(r.Context(), userID, spaceID, input.Favorites)
	})
}

func (s *SpacesService) SpaceTaskInbox() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		items, err := s.database.SpaceTaskInbox(r.Context(), userID, spaceID)
		return map[string]any{"items": items}, err
	})
}

func (s *SpacesService) UpdateSpaceTaskInboxItem() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceTaskInboxInput) (any, error) {
		return nil, s.database.UpdateSpaceTaskInboxItem(r.Context(), userID, spaceID, chi.URLParam(r, "itemID"), input)
	})
}

func (s *SpacesService) DeleteSpaceTaskInboxItem() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.DeleteSpaceTaskInboxItem(r.Context(), userID, spaceID, chi.URLParam(r, "itemID"))
	})
}

func (s *SpacesService) RestoreSpaceTaskInbox() http.HandlerFunc {
	type restore struct {
		IDs []string `json:"ids"`
	}
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input restore) (any, error) {
		return nil, s.database.RestoreSpaceTaskInbox(r.Context(), userID, spaceID, input.IDs)
	})
}

func (s *SpacesService) ReadSpaceTaskInbox() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.ReadSpaceTaskInbox(r.Context(), userID, spaceID)
	})
}

func (s *SpacesService) ClearSpaceTaskInbox() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		return nil, s.database.ClearSpaceTaskInbox(r.Context(), userID, spaceID, r.URL.Query().Get("scope") == "all")
	})
}

func (s *SpacesService) RemindOfSpaceTask() http.HandlerFunc {
	type reminder struct {
		Until time.Time `json:"until"`
	}
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input reminder) (any, error) {
		return nil, s.database.RemindOfSpaceTask(r.Context(), userID, spaceID, chi.URLParam(r, "taskID"), input.Until)
	})
}

func (s *SpacesService) SpaceTaskSubscriptions() http.HandlerFunc {
	return s.taskSpaceAction(http.StatusOK, func(r *http.Request, userID, spaceID string) (any, error) {
		ids, err := s.database.SpaceTaskSubscriptions(r.Context(), userID, spaceID)
		return map[string]any{"task_ids": ids}, err
	})
}

func (s *SpacesService) SpaceTaskSubscription() http.HandlerFunc {
	type subscription struct {
		UserID     string `json:"user_id"`
		Subscribed bool   `json:"subscribed"`
	}
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input subscription) (any, error) {
		people, err := s.database.SubscribeToSpaceTask(r.Context(), userID, spaceID, chi.URLParam(r, "taskID"), input.UserID, input.Subscribed)
		return map[string]any{"subscriber_ids": people}, err
	})
}

func (s *SpacesService) SpaceTaskReaction() http.HandlerFunc {
	return taskSpaceChange(s, http.StatusOK, func(r *http.Request, userID, spaceID string, input db.SpaceTaskReactionInput) (any, error) {
		return s.database.ReactToSpaceTaskComment(r.Context(), userID, spaceID, chi.URLParam(r, "commentID"), input)
	})
}
