package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (o *OperatorAccounts) addCoreCredit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string `json:"id"`
		Cents int64  `json:"cents"`
	}
	if decodeJSON(w, r, &body) != nil {
		return
	}
	if body.ID == "" || len(body.ID) > 128 {
		writeOperatorError(w, operatorInvalid("id must be 1 to 128 characters"))
		return
	}
	if body.Cents <= 0 {
		writeOperatorError(w, operatorInvalid("cents must be a whole number greater than 0"))
		return
	}
	id := chi.URLParam(r, "id")
	if err := o.database.AddCoreCredit(r.Context(), id, body.ID, body.Cents); err != nil {
		writeOperatorError(w, err)
		return
	}
	o.writeAccount(w, r, id, http.StatusOK, nil, nil)
}

func (o *OperatorAccounts) usage(w http.ResponseWriter, r *http.Request) {
	usage, err := o.database.AccountUsage(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeOperatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": usage})
}
