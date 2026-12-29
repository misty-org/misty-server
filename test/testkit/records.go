package testkit

import (
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

// PublicJWK is the public half, as a device gives it to the server.
func (k *ProofKey) PublicJWK() map[string]string { return security.PublicJWK(&k.private.PublicKey) }

// SignRecord signs something other devices check later, such as a Bot's card.
func (k *ProofKey) SignRecord(domain string, payload []byte, version int64) (string, error) {
	return security.SignRecord(k.private, domain, payload, version, time.Now())
}
