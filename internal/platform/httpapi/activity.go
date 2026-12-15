package api

import (
	"net/http"
	"strconv"
)

func (s *AgentThreadService) Activity() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		query := r.URL.Query()
		limit, err := strconv.Atoi(defaultZero(query.Get("limit")))
		if err != nil || limit < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_limit"})
			return
		}
		page, err := s.database.Activity(r.Context(), at.userID, query.Get("filter"), query.Get("before"), limit)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}
