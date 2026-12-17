package testkit

import (
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// HostProof binds a test session's DPoP key to the exact request body.
func (k *ProofKey) HostProof(req security.HostRequest) string {
	id, err := security.GenerateSecureToken()
	if err != nil {
		panic(err)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"rid": req.RequestID, "dev": req.Target, "op": req.Op, "ash": security.HostArgsHash(req.Args),
		"iat": time.Now().Unix(), "jti": id,
	})
	token.Header["typ"] = security.HostProofType
	token.Header["jwk"] = security.PublicJWK(&k.private.PublicKey)
	proof, err := token.SignedString(k.private)
	if err != nil {
		panic(err)
	}
	return proof
}
