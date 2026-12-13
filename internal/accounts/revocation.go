package accounts

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

const sessionEndedSignal = "collab.session_ended"

type revocationSet struct {
	mu      sync.Mutex
	ended   map[string]time.Time
	checked time.Time
}

var revoked = &revocationSet{ended: map[string]time.Time{}}

func RevokeSession(publicID string) {
	if publicID == "" {
		return
	}
	now := time.Now()
	revoked.mu.Lock()
	defer revoked.mu.Unlock()
	if now.Sub(revoked.checked) > security.AccessTokenTTL {
		for id, until := range revoked.ended {
			if !now.Before(until) {
				delete(revoked.ended, id)
			}
		}
		revoked.checked = now
	}
	revoked.ended[publicID] = now.Add(security.AccessTokenTTL + time.Minute)
}

func SessionRevoked(publicID string) bool {
	revoked.mu.Lock()
	defer revoked.mu.Unlock()
	until, ok := revoked.ended[publicID]
	return ok && time.Now().Before(until)
}

func RevokeFromSignal(payload []byte) {
	var signal struct {
		Kind      string `json:"kind"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(payload, &signal) == nil && signal.Kind == sessionEndedSignal {
		RevokeSession(signal.SessionID)
	}
}
