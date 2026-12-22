package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (o *OperatorAccounts) space(w http.ResponseWriter, r *http.Request) {
	space, err := o.database.OperatorSpaceByID(r.Context(), chi.URLParam(r, "spaceID"))
	if errors.Is(err, db.ErrSpaceNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "space_not_found"})
		return
	}
	if err != nil {
		writeOperatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"space": space})
}
