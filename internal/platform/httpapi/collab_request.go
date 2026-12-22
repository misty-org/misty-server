package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (t *CollabTransports) Mount(router chi.Router) {
	router.Get("/v1/collab", t.Socket())
	router.Options("/v1/collab/*", t.Preflight())
}

func (t *CollabTransports) Preflight() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, DPoP")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Expose-Headers", "DPoP-Nonce, WWW-Authenticate")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
	}
}
