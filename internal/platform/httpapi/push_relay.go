package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/push"
)

func PushRelayKey() http.HandlerFunc {
	var published *push.RelayKey
	if cfg, err := push.ConfigFromEnv(); err == nil && len(cfg.SigningKey) > 0 {
		key := push.NewRelayKey(cfg.Origin, cfg.SigningKey)
		published = &key
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		if published == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "push_unavailable"})
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=300")
		writeJSON(w, http.StatusOK, published)
	}
}
