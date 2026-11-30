package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxReportedPullRequestBody = 2 << 20

func (s *SpacesService) SpaceProjectPullRequests() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			PullRequests []db.GitHubPullRequestEvent `json:"pull_requests"`
		}
		if err := decodeJSONUpTo(w, r, &body, maxReportedPullRequestBody); err != nil {
			return
		}
		moved, err := s.database.ApplyProjectPullRequests(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID"), body.PullRequests)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"changed": moved})
	}
}

func (s *SpacesService) SpaceTaskPullRequest() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			db.GitHubPullRequestEvent
			AsAgent string `json:"as_agent"`
		}
		if err := decodeJSON(w, r, &body); err != nil {
			return
		}
		repo, number, valid := db.ParsePullRequestURL(body.URL)
		if !valid {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		event := body.GitHubPullRequestEvent
		event.Repo, event.Number = repo, number
		event.URL = "https://github.com/" + repo + "/pull/" + strconv.Itoa(number)
		task, err := s.database.LinkSpaceTaskPullRequest(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "taskID"), body.AsAgent, event)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, task)
	}
}
