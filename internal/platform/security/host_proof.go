package security

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	HostProofType     = "misty-host+jwt"
	hostProofMaxBytes = 2048
)

type HostRequest struct {
	RequestID string
	Target    string
	Op        string
	Args      []byte
}

type HostProof struct {
	JKT, JTI string
	IssuedAt time.Time
}

type hostProofClaims struct {
	jwt.RegisteredClaims
	RequestID string `json:"rid"`
	Target    string `json:"dev"`
	Op        string `json:"op"`
	ArgsHash  string `json:"ash"`
}

var errHostProof = errors.New("the request's proof is not valid")

func HostArgsHash(args []byte) string {
	sum := sha256.Sum256(args)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func VerifyHostProof(raw string, request HostRequest, jkt string, now time.Time, replay *ReplayCache) (HostProof, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > hostProofMaxBytes || strings.Count(raw, ".") != 2 || !ValidThumbprint(jkt) {
		return HostProof{}, errHostProof
	}
	claims := &hostProofClaims{}
	var keyThumbprint string
	_, err := dpopParser.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		if typ, _ := token.Header["typ"].(string); typ != HostProofType {
			return nil, errHostProof
		}
		if alg, _ := token.Header["alg"].(string); alg != "ES256" {
			return nil, errHostProof
		}
		key, err := parseDPoPJWK(token.Header["jwk"])
		if err != nil {
			return nil, err
		}
		keyThumbprint = Thumbprint(key)
		return key, nil
	})
	if err != nil || keyThumbprint == "" {
		return HostProof{}, errHostProof
	}
	if subtle.ConstantTimeCompare([]byte(keyThumbprint), []byte(jkt)) != 1 {
		return HostProof{}, errHostProof
	}
	if claims.IssuedAt == nil || len(claims.ID) < dpopMinJTILength || len(claims.ID) > dpopMaxJTILength {
		return HostProof{}, errHostProof
	}
	if claims.RequestID != request.RequestID || claims.Target != request.Target || claims.Op != request.Op ||
		subtle.ConstantTimeCompare([]byte(claims.ArgsHash), []byte(HostArgsHash(request.Args))) != 1 {
		return HostProof{}, errHostProof
	}
	age := now.Sub(claims.IssuedAt.Time)
	if age > DPoPMaxAge || age < -DPoPMaxAge {
		return HostProof{}, errHostProof
	}
	if replay != nil && replay.remember("host\x00"+jkt, claims.ID, now) != replayFresh {
		return HostProof{}, errHostProof
	}
	return HostProof{JKT: jkt, JTI: claims.ID, IssuedAt: claims.IssuedAt.Time}, nil
}
