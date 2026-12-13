package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const pushRelayLinkTimeout = 30 * time.Second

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

type pushRelayLinker func(ctx context.Context) (push.RelayLinkAnswer, error)

func pushRelayLinkerFromEnv(database *db.Database) pushRelayLinker {
	cfg, err := push.ConfigFromEnv()
	if err != nil || cfg.Apple != push.AppleRelay {
		return nil
	}
	relay := push.NewRelay(cfg.RelayURL, cfg.Origin, cfg.SigningKey)
	relay.Alerts = database
	return func(ctx context.Context) (push.RelayLinkAnswer, error) { return relay.Link(ctx, true) }
}

func linkPushRelay(w http.ResponseWriter, r *http.Request, link pushRelayLinker) {
	if link == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "push_relay_off"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pushRelayLinkTimeout)
	defer cancel()
	answer, err := link(ctx)
	if err != nil {
		code := ""
		var relayErr *push.RelayError
		if errors.As(err, &relayErr) {
			code = relayErr.Code
		}
		log.Printf("push: re-link to the relay failed: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "push_relay_refused", "relay": code})
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

func LinkPushRelay(database *db.Database) http.HandlerFunc {
	link := pushRelayLinkerFromEnv(database)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		owner, err := database.IsServerOwner(r.Context(), userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !owner {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "not_server_owner"})
			return
		}
		linkPushRelay(w, r, link)
	}
}

func OperatorLinkPushRelay(database *db.Database) http.HandlerFunc {
	link := pushRelayLinkerFromEnv(database)
	return func(w http.ResponseWriter, r *http.Request) {
		linkPushRelay(w, r, link)
	}
}
