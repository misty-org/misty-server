package api

import (
	"context"
	"net/http"
	"time"
)

func (o *OperatorAccounts) agentRunHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	health, err := o.database.AgentRunHealth(ctx)
	if err != nil {
		writeOperatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, health)
}
