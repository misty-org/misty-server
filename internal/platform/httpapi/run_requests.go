package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	// RunRequestKeyHeader names one change a run asks for, so that asking again after a lost answer doesn't do it twice.
	RunRequestKeyHeader = "Idempotency-Key"
	// RunRequestReplayedHeader is on an answer that was given before.
	RunRequestReplayedHeader = "Idempotency-Replayed"
	// The longest answer that is kept. One that is longer can't be given again.
	maxRunAnswerBytes = 1 << 20
)

// keyedRequest is one change of a run that its computer gave a key. It is nil for everything else.
type keyedRequest struct {
	database *db.Database
	key      db.RunRequestKey
}

// claimRunRequest finds out whether a run's change is asked for the first time. When it isn't, or can't be, the answer is
// written already.
func claimRunRequest(w http.ResponseWriter, r *http.Request, database *db.Database, run *db.OwnerRun, route string) (*keyedRequest, bool) {
	given, named := r.Header[http.CanonicalHeaderKey(RunRequestKeyHeader)]
	if !named || r.Method == http.MethodGet || route == "POST /me/runs/check" {
		return nil, true
	}
	name := strings.TrimSpace(strings.Join(given, ","))
	if name == "" || len(name) > db.MaxRunRequestKey || strings.ContainsFunc(name, func(c rune) bool { return c < ' ' || c > '~' }) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_idempotency_key"})
		return nil, false
	}
	hash := sha256.New()
	_, _ = io.WriteString(hash, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery+"\n")
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRunRequestBytes))
		if err != nil {
			_ = rejectInvalidJSON(w)
			return nil, false
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		_, _ = hash.Write(raw)
	}
	keyed := &keyedRequest{database: database, key: db.RunRequestKey{Run: run, Key: name, Route: route, Hash: hex.EncodeToString(hash.Sum(nil))}}
	before, err := database.ClaimRunRequest(r.Context(), keyed.key)
	switch {
	case errors.Is(err, db.ErrRunRequestReused):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "idempotency_key_reused"})
	case errors.Is(err, db.ErrRunRequestGoing):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "request_in_progress"})
	case errors.Is(err, db.ErrRunRequestUnknown):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "request_unknown"})
	case err != nil:
		writeBotError(w, err, nil)
	case before != nil:
		w.Header().Set(RunRequestReplayedHeader, "true")
		w.Header().Set("Cache-Control", "no-store")
		if before.ContentType != "" {
			w.Header().Set("Content-Type", before.ContentType)
		}
		w.WriteHeader(before.Status)
		_, _ = w.Write(before.Body)
	default:
		return keyed, true
	}
	return nil, false
}

// release lets go of the key when the change never began.
func (k *keyedRequest) release(ctx context.Context) {
	if k == nil {
		return
	}
	if err := k.database.ReleaseRunRequest(context.WithoutCancel(ctx), k.key); err != nil {
		log.Printf("Letting go of a run's request didn't work: %v", err)
	}
}

// serve does a run's request and settles what came of it. What was used up for a change that wasn't made is given back
// with forgive. A change with a key goes on when its computer hangs up, so that its answer is there when it asks again.
func (k *keyedRequest) serve(w http.ResponseWriter, r *http.Request, next http.Handler, forgive func(context.Context) error) {
	answer := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
	if k == nil {
		next.ServeHTTP(answer, r)
		if answer.Status() >= http.StatusBadRequest {
			settled(forgive(context.WithoutCancel(r.Context())))
		}
		return
	}
	after := context.WithoutCancel(r.Context())
	ctx, cancel := context.WithTimeout(after, db.RunRequestTimeout)
	defer cancel()
	ctx, watch := db.WatchWrites(ctx)
	said := &answerCopy{}
	answer.Tee(said)
	status := http.StatusInternalServerError
	defer func() {
		switch {
		case status < http.StatusBadRequest && !said.tooLong:
			settled(k.database.KeepRunRequest(after, k.key, &db.RunRequestAnswer{
				Status: status, ContentType: answer.Header().Get("Content-Type"), Body: said.body.Bytes()}))
		case status < http.StatusBadRequest || (status >= http.StatusInternalServerError && watch.Kept()):
			settled(k.database.KeepRunRequest(after, k.key, nil))
		default:
			settled(errors.Join(forgive(after), k.database.ReleaseRunRequest(after, k.key)))
		}
	}()
	next.ServeHTTP(answer, r.WithContext(ctx))
	if status = answer.Status(); status == 0 {
		status = http.StatusOK
	}
}

func settled(err error) {
	if err != nil {
		log.Printf("Settling a run's request didn't work: %v", err)
	}
}

// answerCopy keeps an answer while it is sent, up to what is worth keeping.
type answerCopy struct {
	body    bytes.Buffer
	tooLong bool
}

func (a *answerCopy) Write(part []byte) (int, error) {
	if a.tooLong = a.tooLong || a.body.Len()+len(part) > maxRunAnswerBytes; !a.tooLong {
		a.body.Write(part)
	}
	return len(part), nil
}
