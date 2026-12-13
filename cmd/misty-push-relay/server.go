package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const (
	fetchTimeout = 10 * time.Second
	sendTimeout  = 30 * time.Second
	maxExpiry    = 24 * time.Hour
	minToken     = 32
	maxToken     = 512
)

type appleSender interface {
	Send(ctx context.Context, due db.DuePush, notice push.Notice) push.Outcome
}

type keyFetcher func(ctx context.Context, origin string) ([]byte, error)

type relay struct {
	origins *originBook
	sealer  *sealer
	apple   appleSender
	fetch   keyFetcher
	now     func() time.Time
	limits  *limiter
	nonces  *nonceBook
	sent    atomic.Int64
	refused atomic.Int64
}

type caller struct {
	origin   string
	key      ed25519.PublicKey
	body     []byte
	mismatch bool
	sig      push.RelaySignature
}

func newRelay(origins *originBook, sealer *sealer, apple appleSender, fetch keyFetcher) *relay {
	return &relay{origins: origins, sealer: sealer, apple: apple, fetch: fetch, now: time.Now, limits: newLimiter(),
		nonces: newNonceBook(2*push.RelayClockSkew + time.Minute)}
}

func (rl *relay) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", rl.health)
	mux.HandleFunc("POST "+push.RelayLinkRoute, rl.link)
	mux.HandleFunc("POST "+push.RelayTargetsRoute, rl.signed(rl.register))
	mux.HandleFunc("POST "+push.RelayPushRoute, rl.signed(rl.push))
	return mux
}

func answer(w http.ResponseWriter, status int, code, reason string) {
	if status == http.StatusOK {
		writeJSON(w, status, map[string]string{"code": code})
		return
	}
	writeJSON(w, status, push.RelayAnswer{Code: code, Reason: reason})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (rl *relay) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "origins": rl.origins.count(), "sent": rl.sent.Load(), "refused": rl.refused.Load()})
}

func (rl *relay) authenticate(w http.ResponseWriter, r *http.Request) (caller, bool) {
	if r.ContentLength > push.RelayMaxBody {
		answer(w, http.StatusRequestEntityTooLarge, push.RelayInvalid, "size")
		return caller{}, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, push.RelayMaxBody))
	if err != nil {
		answer(w, http.StatusRequestEntityTooLarge, push.RelayInvalid, "size")
		return caller{}, false
	}
	now := rl.now()
	sig, err := push.ReadRelaySignature(r, body, now)
	if err != nil {
		reason := "signature"
		if errors.Is(err, push.ErrRelayOrigin) {
			reason = "origin"
		}
		answer(w, http.StatusUnauthorized, push.RelayUnauthorized, reason)
		return caller{}, false
	}
	c := caller{origin: sig.Origin, body: body, sig: sig}
	if pinned, ok := rl.origins.key(sig.Origin); ok {
		c.key, c.mismatch = pinned, !sig.VerifiedBy(pinned)
	} else {
		key, status, code, reason := rl.enroll(r.Context(), sig)
		if status != 0 {
			answer(w, status, code, reason)
			return caller{}, false
		}
		c.key = key
	}
	if !c.mismatch && !rl.nonces.first(sig.Origin+"\n"+sig.Nonce, sig.At, now) {
		answer(w, http.StatusUnauthorized, push.RelayUnauthorized, "replayed")
		return caller{}, false
	}
	return c, true
}

func (rl *relay) published(ctx context.Context, origin string) (ed25519.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	raw, err := rl.fetch(ctx, origin)
	if err != nil {
		return nil, err
	}
	return push.ParseRelayKey(raw, origin)
}

func (rl *relay) enroll(ctx context.Context, sig push.RelaySignature) (ed25519.PublicKey, int, string, string) {
	now := rl.now()
	if ok, _ := rl.limits.allow("enroll", anyEnrollRate, now); !ok {
		return nil, http.StatusTooManyRequests, push.RelayRateLimited, "enroll"
	}
	if ok, _ := rl.limits.allow("enroll\n"+sig.Origin, originEnrollRate, now); !ok {
		return nil, http.StatusTooManyRequests, push.RelayRateLimited, "enroll"
	}
	key, err := rl.published(ctx, sig.Origin)
	if err != nil {
		log.Printf("enroll %s: the published key could not be read: %v", sig.Origin, err)
		return nil, http.StatusBadGateway, push.RelayUnreachable, "key"
	}
	if !sig.VerifiedBy(key) {
		return nil, http.StatusUnauthorized, push.RelayUnauthorized, "signature"
	}
	switch err := rl.origins.pin(sig.Origin, key, now); {
	case errors.Is(err, errKeyChanged):
		return nil, http.StatusConflict, push.RelayKeyChanged, ""
	case err != nil:
		log.Printf("enroll %s: %v", sig.Origin, err)
		return nil, http.StatusServiceUnavailable, push.RelayUnavailable, "store"
	}
	log.Printf("linked %s", sig.Origin)
	return key, 0, "", ""
}

func (rl *relay) signed(next func(http.ResponseWriter, *http.Request, caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := rl.authenticate(w, r)
		if !ok {
			return
		}
		if c.mismatch {
			answer(w, http.StatusConflict, push.RelayKeyChanged, "")
			return
		}
		rl.origins.seen(c.origin, rl.now())
		next(w, r, c)
	}
}

func (rl *relay) link(w http.ResponseWriter, r *http.Request) {
	c, ok := rl.authenticate(w, r)
	if !ok {
		return
	}
	var request push.RelayLinkRequest
	if err := push.DecodeStrict(c.body, &request); err != nil {
		answer(w, http.StatusBadRequest, push.RelayInvalid, "body")
		return
	}
	if !c.mismatch {
		writeJSON(w, http.StatusOK, push.RelayLinkAnswer{Linked: true})
		return
	}
	if !request.Relink {
		answer(w, http.StatusConflict, push.RelayKeyChanged, "")
		return
	}
	now := rl.now()
	if ok, wait := rl.limits.allow("relink\n"+c.origin, originRelinkRate, now); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
		answer(w, http.StatusTooManyRequests, push.RelayRateLimited, "relink")
		return
	}
	key, err := rl.published(r.Context(), c.origin)
	if err != nil {
		log.Printf("relink %s: the published key could not be read: %v", c.origin, err)
		answer(w, http.StatusBadGateway, push.RelayUnreachable, "key")
		return
	}
	if !c.sig.VerifiedBy(key) {
		answer(w, http.StatusUnauthorized, push.RelayUnauthorized, "signature")
		return
	}
	if !rl.nonces.first(c.origin+"\n"+c.sig.Nonce, c.sig.At, now) {
		answer(w, http.StatusUnauthorized, push.RelayUnauthorized, "replayed")
		return
	}
	if err := rl.origins.repin(c.origin, c.key, key, now); err != nil {
		answer(w, http.StatusConflict, push.RelayKeyChanged, "")
		return
	}
	log.Printf("relinked %s to a new key; its earlier targets no longer open", c.origin)
	writeJSON(w, http.StatusOK, push.RelayLinkAnswer{Linked: true, Relinked: true})
}

func appleKind(kind string) bool {
	return kind == db.PushKindAPNs || kind == db.PushKindAPNsStart || kind == db.PushKindAPNsActivity
}

func hexToken(token string) bool {
	if len(token) < minToken || len(token) > maxToken || len(token)%2 != 0 {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

func (rl *relay) register(w http.ResponseWriter, _ *http.Request, c caller) {
	var request push.RelayTargetRequest
	if err := push.DecodeStrict(c.body, &request); err != nil {
		answer(w, http.StatusBadRequest, push.RelayInvalid, "body")
		return
	}
	if !appleKind(request.Kind) || !hexToken(request.Token) ||
		(request.Environment != db.PushEnvironmentSandbox && request.Environment != db.PushEnvironmentProduction) {
		answer(w, http.StatusBadRequest, push.RelayInvalid, "target")
		return
	}
	if ok, wait := rl.limits.allow("targets\n"+c.origin, originTargetRate, rl.now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
		answer(w, http.StatusTooManyRequests, push.RelayRateLimited, "targets")
		return
	}
	id, err := rl.sealer.seal(c.origin, c.key, target{Kind: request.Kind, Environment: request.Environment, Token: request.Token})
	if err != nil {
		answer(w, http.StatusServiceUnavailable, push.RelayUnavailable, "seal")
		return
	}
	writeJSON(w, http.StatusOK, push.RelayTargetAnswer{Target: id})
}

func targetKey(origin, token string) string {
	sum := sha256.Sum256([]byte(origin + "\n" + token))
	return "target\n" + hex.EncodeToString(sum[:])
}

func (rl *relay) push(w http.ResponseWriter, r *http.Request, c caller) {
	var request push.RelayPushRequest
	if err := push.DecodeStrict(c.body, &request); err != nil {
		rl.refused.Add(1)
		answer(w, http.StatusBadRequest, push.RelayInvalid, "body")
		return
	}
	notice, err := push.ParseNotice(request.Notice)
	if err != nil {
		rl.refused.Add(1)
		answer(w, http.StatusBadRequest, push.RelayInvalid, "notice")
		return
	}
	t, err := rl.sealer.open(c.origin, c.key, request.Target)
	if err != nil {
		answer(w, http.StatusNotFound, push.RelayUnknownTarget, "")
		return
	}
	if !slices.Contains(notice.PushKinds(), t.Kind) {
		rl.refused.Add(1)
		answer(w, http.StatusBadRequest, push.RelayInvalid, "kind")
		return
	}
	now := rl.now()
	expires := time.Unix(request.ExpiresAt, 0)
	if !expires.After(now) {
		answer(w, http.StatusBadRequest, push.RelayInvalid, "expired")
		return
	}
	if latest := now.Add(maxExpiry); expires.After(latest) {
		expires = latest
	}
	for _, limit := range []struct {
		key  string
		rate rate
	}{{"push\n" + c.origin, originPushRate}, {targetKey(c.origin, t.Token), targetPushRate}} {
		if ok, wait := rl.limits.allow(limit.key, limit.rate, now); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
			answer(w, http.StatusTooManyRequests, push.RelayRateLimited, "push")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), sendTimeout)
	defer cancel()
	outcome := rl.apple.Send(ctx, db.DuePush{TargetID: "relay", Kind: t.Kind, Environment: t.Environment, Token: t.Token,
		ExpiresAt: expires, Code: string(notice.Code)}, notice)
	switch outcome.Kind {
	case push.Sent:
		rl.sent.Add(1)
		answer(w, http.StatusOK, "sent", "")
	case push.Gone:
		answer(w, http.StatusGone, push.RelayTargetGone, outcome.Reason)
	case push.Dropped:
		rl.refused.Add(1)
		answer(w, http.StatusBadRequest, push.RelayRefused, outcome.Reason)
	default:
		if outcome.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(outcome.RetryAfter.Seconds()))))
		}
		answer(w, http.StatusServiceUnavailable, push.RelayUnavailable, outcome.Reason)
	}
}
