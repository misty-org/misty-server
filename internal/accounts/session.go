package accounts

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/internal/platform/transport"
)

const SessionCookieName = "misty_session"

var (
	ErrNoSession      = errors.New("no session was presented")
	ErrInvalidSession = errors.New("the session is not valid")
	ErrProofMissing   = errors.New("a DPoP proof is required")
)

const (
	schemeNone = iota
	schemeBearer
	schemeDPoP
	schemeCookie
)

var dpopVerifier atomic.Pointer[security.DPoPVerifier]

func UseDPoP(verifier *security.DPoPVerifier) { dpopVerifier.Store(verifier) }

func currentDPoP() (*security.DPoPVerifier, error) {
	if verifier := dpopVerifier.Load(); verifier != nil {
		return verifier, nil
	}
	verifier, err := security.DPoPVerifierFromEnv()
	if err != nil {
		return nil, err
	}
	dpopVerifier.CompareAndSwap(nil, verifier)
	return dpopVerifier.Load(), nil
}

type proofCheck struct {
	proof security.DPoPProof
	err   error
}

type sessionCheck struct {
	done    bool
	claims  *security.SessionClaims
	failure error
	err     error
}

type requestState struct {
	header  http.Header
	session sessionCheck
	proofs  map[string]proofCheck
}

type requestStateKey struct{}

func SessionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := &requestState{header: w.Header(), proofs: map[string]proofCheck{}}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestStateKey{}, state)))
	})
}

func stateOf(r *http.Request) *requestState {
	state, _ := r.Context().Value(requestStateKey{}).(*requestState)
	return state
}

func AuthorizationToken(r *http.Request) (string, string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	token = strings.TrimSpace(token)
	if !ok || token == "" {
		return "", "", false
	}
	switch {
	case strings.EqualFold(scheme, security.DPoPScheme):
		return token, security.DPoPScheme, true
	case strings.EqualFold(scheme, "Bearer"):
		return token, "Bearer", true
	}
	return "", "", false
}

func presentedAccessToken(r *http.Request) (string, int) {
	if token, scheme, ok := AuthorizationToken(r); ok {
		if scheme == security.DPoPScheme {
			return token, schemeDPoP
		}
		return token, schemeBearer
	}
	if cookie, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(cookie.Value) != "" {
		return cookie.Value, schemeCookie
	}
	return "", schemeNone
}

func BearerTokenFromRequest(r *http.Request) (string, bool) {
	token, scheme, ok := AuthorizationToken(r)
	if !ok || scheme != "Bearer" {
		return "", false
	}
	return token, true
}

func proofTargets(r *http.Request, verifier *security.DPoPVerifier) []string {
	path := r.URL.EscapedPath()
	origin := verifier.Origin()
	if public, err := url.Parse(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL"))); err == nil && public.Scheme != "" && public.Host != "" {
		origin = public.Scheme + "://" + public.Host
	}
	targets := []string{origin + path}
	if strings.TrimSpace(config.Getenv("MISTY_ENVIRONMENT")) == "production" {
		return targets
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	for _, host := range []string{r.Host, r.Header.Get("X-Forwarded-Host")} {
		if host = strings.TrimSpace(host); host != "" && !strings.ContainsAny(host, "/@ ,") {
			targets = append(targets, scheme+"://"+host+path)
		}
	}
	return targets
}

func DPoPChallenge(header http.Header, err error) {
	code := security.DPoPErrorCode(err)
	if code == "" {
		code = security.DPoPInvalidProof
	}
	header.Set("WWW-Authenticate", `DPoP error="`+code+`", algs="ES256"`)
	if verifier, verr := currentDPoP(); verr == nil {
		header.Set(security.DPoPNonceHeader, verifier.Nonce(time.Now()))
	}
}

func RequestProof(r *http.Request) (security.DPoPProof, error) {
	values := r.Header.Values(security.DPoPHeader)
	if len(values) == 0 {
		return security.DPoPProof{}, ErrProofMissing
	}
	state := stateOf(r)
	if len(values) != 1 {
		err := &security.DPoPError{Code: security.DPoPInvalidProof, Reason: "send one proof"}
		if state != nil {
			DPoPChallenge(state.header, err)
		}
		return security.DPoPProof{}, err
	}
	if state != nil {
		if cached, ok := state.proofs[values[0]]; ok {
			return cached.proof, cached.err
		}
	}
	verifier, err := currentDPoP()
	if err != nil {
		return security.DPoPProof{}, err
	}
	proof, err := verifier.Check(values[0], r.Method, proofTargets(r, verifier), time.Now())
	if state != nil {
		state.proofs[values[0]] = proofCheck{proof: proof, err: err}
		if err != nil {
			DPoPChallenge(state.header, err)
		}
	}
	return proof, err
}

func CheckProof(r *http.Request, raw string) (security.DPoPProof, error) {
	verifier, err := currentDPoP()
	if err != nil {
		return security.DPoPProof{}, err
	}
	return verifier.Check(raw, r.Method, proofTargets(r, verifier), time.Now())
}

func checkSession(r *http.Request) sessionCheck {
	token, scheme := presentedAccessToken(r)
	if scheme == schemeNone {
		return sessionCheck{failure: ErrNoSession}
	}
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		return sessionCheck{err: err}
	}
	claims, err := signer.Verify(token, "access")
	if err != nil {
		return sessionCheck{failure: ErrInvalidSession}
	}
	if scheme == schemeBearer {
		failure := &security.DPoPError{Code: security.DPoPInvalidProof, Reason: "a bound token needs the DPoP scheme"}
		if state := stateOf(r); state != nil {
			DPoPChallenge(state.header, failure)
		}
		return sessionCheck{failure: failure}
	}
	proof, err := RequestProof(r)
	if errors.Is(err, ErrProofMissing) {
		failure := &security.DPoPError{Code: security.DPoPInvalidProof, Reason: "a DPoP proof is required"}
		if state := stateOf(r); state != nil {
			DPoPChallenge(state.header, failure)
		}
		return sessionCheck{failure: failure}
	}
	if err != nil {
		if security.DPoPErrorCode(err) == "" {
			return sessionCheck{err: err}
		}
		return sessionCheck{failure: err}
	}
	if subtle.ConstantTimeCompare([]byte(proof.JKT), []byte(claims.JKT())) != 1 ||
		(scheme == schemeDPoP && subtle.ConstantTimeCompare([]byte(proof.ATH), []byte(security.AccessTokenHash(token))) != 1) {
		failure := &security.DPoPError{Code: security.DPoPInvalidProof, Reason: "the proof does not match the token"}
		if state := stateOf(r); state != nil {
			DPoPChallenge(state.header, failure)
		}
		return sessionCheck{failure: failure}
	}
	if SessionRevoked(security.SessionPublicID(claims.SessionID)) {
		return sessionCheck{failure: ErrInvalidSession}
	}
	return sessionCheck{claims: claims}
}

func session(r *http.Request) sessionCheck {
	state := stateOf(r)
	if state != nil && state.session.done {
		return state.session
	}
	check := checkSession(r)
	check.done = true
	if state != nil {
		state.session = check
	}
	return check
}

func VerifiedSession(r *http.Request) (*security.SessionClaims, error) {
	check := session(r)
	if check.err != nil {
		return nil, check.err
	}
	if check.failure != nil {
		return nil, check.failure
	}
	return check.claims, nil
}

func SessionUserID(r *http.Request) (string, error) {
	check := session(r)
	if check.err != nil {
		return "", check.err
	}
	if check.claims == nil {
		return "", nil
	}
	return check.claims.Subject, nil
}

func SessionID(r *http.Request) string {
	if check := session(r); check.claims != nil {
		return check.claims.SessionID
	}
	return ""
}

func AuthenticatedUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	user, err := SessionUserID(r)
	if err != nil {
		transport.WriteJSON(w, 500, map[string]string{"code": "internal_error"})
		return "", false
	}
	if user == "" {
		transport.WriteJSON(w, 401, map[string]string{"code": "not_authenticated"})
		return "", false
	}
	return user, true
}
