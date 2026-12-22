package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func spaceSearchLimit(r *http.Request) int {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 || limit > 50 {
		return 20
	}
	return limit
}

func spaceSearchText(r *http.Request) (string, bool) {
	text := strings.TrimSpace(r.URL.Query().Get("q"))
	return text, text != "" && len([]rune(text)) <= db.SpaceSearchMaxQuery
}

func (s *SpacesService) Search() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		text, valid := spaceSearchText(r)
		if !valid {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		valid = validSpaceSearchKinds(r.URL.Query().Get("kinds"))
		if !valid {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		hits, err := s.database.SearchSpaces(r.Context(), userID, text, strings.TrimSpace(r.URL.Query().Get("space_id")), spaceSearchLimit(r))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		results := make([]map[string]any, 0, len(hits))
		for _, hit := range hits {
			results = append(results, map[string]any{
				"kind": hit.Kind, "id": hit.ID, "title": hit.Title, "excerpt": textExcerpt(hit.Text),
				"space_id": hit.SpaceID, "space": hit.SpaceName,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	}
}

func (s *SpacesService) SearchMessages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		text, valid := spaceSearchText(r)
		if !valid {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		messages, err := s.database.SearchSpaceMessages(r.Context(), userID, chi.URLParam(r, "spaceID"), text, spaceSearchLimit(r))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages, "count": len(messages)})
	}
}

func validSpaceSearchKinds(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return true
	}
	for _, name := range strings.Split(raw, ",") {
		switch strings.TrimSpace(name) {
		case "message", "messages":
		default:
			return false
		}
	}
	return true
}
