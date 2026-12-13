package security

import (
	"crypto/ecdsa"
	"crypto/subtle"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const (
	DPoPScheme          = "DPoP"
	DPoPHeader          = "DPoP"
	DPoPNonceHeader     = "DPoP-Nonce"
	DPoPInvalidProof    = "invalid_dpop_proof"
	DPoPUseNonce        = "use_dpop_nonce"
	DPoPMaxAge          = 60 * time.Second
	dpopProofType       = "dpop+jwt"
	dpopMaxProofBytes   = 4096
	dpopDefaultReplay   = 1 << 20
	dpopMinJTILength    = 16
	dpopMaxJTILength    = 128
	dpopMaxNonceLength  = 64
	dpopMaxClaimsLength = 2048
)

type DPoPProof struct {
	JKT, JTI, HTM, HTU, ATH, Nonce string
	IssuedAt                       time.Time
}

type DPoPError struct {
	Code   string
	Reason string
}

func (e *DPoPError) Error() string { return e.Code + ": " + e.Reason }

func dpopInvalid(reason string) error { return &DPoPError{Code: DPoPInvalidProof, Reason: reason} }

func dpopNonce(reason string) error { return &DPoPError{Code: DPoPUseNonce, Reason: reason} }

func DPoPErrorCode(err error) string {
	var proof *DPoPError
	if errors.As(err, &proof) {
		return proof.Code
	}
	return ""
}

type dpopClaims struct {
	jwt.RegisteredClaims
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	ATH   string `json:"ath,omitempty"`
	Nonce string `json:"nonce,omitempty"`
}

var dpopParser = jwt.NewParser(jwt.WithValidMethods([]string{"ES256"}), jwt.WithoutClaimsValidation())

func ParseDPoPProof(raw string) (DPoPProof, *ecdsa.PublicKey, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > dpopMaxProofBytes || strings.Count(raw, ".") != 2 {
		return DPoPProof{}, nil, dpopInvalid("the proof is not a compact JWS")
	}
	var key *ecdsa.PublicKey
	claims := &dpopClaims{}
	_, err := dpopParser.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		if typ, _ := token.Header["typ"].(string); typ != dpopProofType {
			return nil, errors.New("the proof's type is not dpop+jwt")
		}
		if alg, _ := token.Header["alg"].(string); alg != "ES256" {
			return nil, errors.New("the proof is not ES256")
		}
		parsed, err := parseDPoPJWK(token.Header["jwk"])
		if err != nil {
			return nil, err
		}
		key = parsed
		return parsed, nil
	})
	if err != nil || key == nil {
		return DPoPProof{}, nil, dpopInvalid("the proof's signature or key is not valid")
	}
	if claims.IssuedAt == nil || claims.HTM == "" || claims.HTU == "" ||
		len(claims.ID) < dpopMinJTILength || len(claims.ID) > dpopMaxJTILength ||
		len(claims.Nonce) > dpopMaxNonceLength || len(claims.HTU)+len(claims.ATH) > dpopMaxClaimsLength {
		return DPoPProof{}, nil, dpopInvalid("the proof's claims are incomplete")
	}
	jkt := Thumbprint(key)
	if jkt == "" {
		return DPoPProof{}, nil, dpopInvalid("the proof's key has no thumbprint")
	}
	return DPoPProof{JKT: jkt, JTI: claims.ID, HTM: claims.HTM, HTU: claims.HTU, ATH: claims.ATH,
		Nonce: claims.Nonce, IssuedAt: claims.IssuedAt.Time}, key, nil
}

func normalizeDPoPTarget(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", false
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	return scheme + "://" + strings.ToLower(parsed.Host) + path, true
}

func dpopTargetMatches(htu string, targets []string) bool {
	got, ok := normalizeDPoPTarget(htu)
	if !ok {
		return false
	}
	for _, target := range targets {
		if want, ok := normalizeDPoPTarget(target); ok && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

func checkDPoP(raw, method string, targets []string, accessToken string, now time.Time, nonces *NonceSource, replay *ReplayCache) (DPoPProof, error) {
	proof, _, err := ParseDPoPProof(raw)
	if err != nil {
		return DPoPProof{}, err
	}
	if proof.HTM != method {
		return DPoPProof{}, dpopInvalid("the proof names another method")
	}
	if !dpopTargetMatches(proof.HTU, targets) {
		return DPoPProof{}, dpopInvalid("the proof names another address")
	}
	if accessToken != "" && subtle.ConstantTimeCompare([]byte(proof.ATH), []byte(AccessTokenHash(accessToken))) != 1 {
		return DPoPProof{}, dpopInvalid("the proof names another access token")
	}
	age := now.Sub(proof.IssuedAt)
	fresh := age <= DPoPMaxAge && age >= -DPoPMaxAge
	if proof.Nonce != "" {
		if nonces == nil || !nonces.Valid(proof.Nonce, now) {
			return DPoPProof{}, dpopNonce("the proof's nonce has expired")
		}
	} else if !fresh {
		return DPoPProof{}, dpopNonce("the proof's time is outside the window")
	}
	if replay != nil {
		switch replay.remember(proof.JKT, proof.JTI, now) {
		case replaySeen:
			return DPoPProof{}, dpopInvalid("the proof was already used")
		case replayFull:
			return DPoPProof{}, dpopNonce("the server is busy checking proofs")
		}
	}
	return proof, nil
}

func VerifyDPoP(raw, method, url, accessToken string, now time.Time, nonces *NonceSource, replay *ReplayCache) (DPoPProof, error) {
	return checkDPoP(raw, method, []string{url}, accessToken, now, nonces, replay)
}

type DPoPVerifier struct {
	nonces *NonceSource
	replay *ReplayCache
	origin string
}

func NewDPoPVerifier(signingKey []byte, publicOrigin string, maxReplay int) *DPoPVerifier {
	if maxReplay < 1 {
		maxReplay = dpopDefaultReplay
	}
	return &DPoPVerifier{nonces: NewNonceSource(signingKey), replay: NewReplayCache(maxReplay),
		origin: strings.TrimRight(publicOrigin, "/")}
}

func DPoPVerifierFromEnv() (*DPoPVerifier, error) {
	raw := strings.TrimSpace(config.Getenv("MISTY_AUTH_SIGNING_KEY"))
	if raw == "" {
		return nil, errors.New("MISTY_AUTH_SIGNING_KEY is required")
	}
	key, err := decodeSessionKey(raw)
	if err != nil {
		return nil, err
	}
	public, err := url.Parse(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL")))
	if err != nil || public.Scheme == "" || public.Host == "" {
		return nil, errors.New("MISTY_PUBLIC_API_URL must be an absolute URL for DPoP proofs")
	}
	return NewDPoPVerifier(key, public.Scheme+"://"+public.Host, dpopDefaultReplay), nil
}

func (v *DPoPVerifier) Origin() string { return v.origin }

func (v *DPoPVerifier) Nonce(now time.Time) string { return v.nonces.Current(now) }

func (v *DPoPVerifier) Check(raw, method string, targets []string, now time.Time) (DPoPProof, error) {
	return checkDPoP(raw, method, targets, "", now, v.nonces, v.replay)
}
