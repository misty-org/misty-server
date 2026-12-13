package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (o *OperatorAccounts) usage(w http.ResponseWriter, r *http.Request) {
	usage, err := o.database.AccountUsage(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeOperatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": usage})
}
