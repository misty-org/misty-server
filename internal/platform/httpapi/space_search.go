package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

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

func parseSearchTime(raw string) (*time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return &t, true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return &t, true
	}
	return nil, false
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
		q := r.URL.Query()
		text := strings.TrimSpace(q.Get("q"))
		if len([]rune(text)) > db.SpaceSearchMaxQuery {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		before, okB := parseSearchTime(q.Get("before"))
		after, okA := parseSearchTime(q.Get("after"))
		if !okB || !okA {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		var pinnedPtr *bool
		if raw := strings.TrimSpace(q.Get("pinned")); raw != "" {
			val := raw == "1" || raw == "true"
			pinnedPtr = &val
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		filter := db.SpaceSearchFilter{
			Query:          text,
			FromUserID:     strings.TrimSpace(q.Get("from")),
			ConversationID: strings.TrimSpace(q.Get("in")),
			MentionsUserID: strings.TrimSpace(q.Get("mentions")),
			Has:            strings.TrimSpace(q.Get("has")),
			Before:         before,
			After:          after,
			Pinned:         pinnedPtr,
			AuthorKind:     strings.TrimSpace(q.Get("author_kind")),
			Sort:           strings.TrimSpace(q.Get("sort")),
			Limit:          spaceSearchLimit(r),
			Offset:         offset,
		}
		if !filter.HasAnyCriteria() {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		messages, hasMore, total, err := s.database.SearchSpaceMessagesFiltered(r.Context(), userID, chi.URLParam(r, "spaceID"), filter)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"messages": messages,
			"count":    len(messages),
			"total":    total,
			"has_more": hasMore,
			"offset":   filter.Offset,
		})
	}
}

func (s *SpacesService) SharedMedia() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		files, links, err := s.database.ChannelSharedMedia(
			r.Context(), userID, chi.URLParam(r, "spaceID"),
			strings.TrimSpace(q.Get("conversation_id")),
			strings.TrimSpace(q.Get("kind")),
			strings.TrimSpace(q.Get("q")),
			strings.TrimSpace(q.Get("from")),
			limit, offset,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files, "links": links})
	}
}

func (s *SpacesService) MessageByDate() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		q := r.URL.Query()
		target, okDate := parseSearchTime(q.Get("date"))
		if !okDate || target == nil {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		messageID, err := s.database.SpaceMessageByDate(
			r.Context(), userID, chi.URLParam(r, "spaceID"),
			strings.TrimSpace(q.Get("conversation_id")), *target,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"message_id": messageID})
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
