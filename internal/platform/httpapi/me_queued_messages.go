package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func writeQueueError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrQueueFull):
		writeJSON(w, http.StatusInsufficientStorage, map[string]string{"code": "queue_full"})
	case errors.Is(err, db.ErrQueueTaken):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "already_started"})
	case errors.Is(err, db.ErrBotBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "bot_busy"})
	case errors.Is(err, db.ErrDeviceNotConfirmed):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_not_confirmed"})
	default:
		writeOwnerSyncError(w, err, nil)
	}
}

func queuedID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id := chi.URLParam(r, name)
	if !hostIDPattern.MatchString(id) {
		writeQueueError(w, db.ErrOwnerSyncInvalid)
		return "", false
	}
	return id, true
}

func queueRequester(w http.ResponseWriter, r *http.Request, database *db.Database) (string, db.SessionBinding, bool) {
	userID, ok := authenticatedUser(w, r, database)
	if !ok {
		return "", db.SessionBinding{}, false
	}
	bound, err := database.SessionBinding(r.Context(), userID, currentSessionHash(r))
	if err != nil {
		writeQueueError(w, err)
		return "", bound, false
	}
	if bound.DeviceID == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_required"})
		return "", bound, false
	}
	return userID, bound, true
}

func PutQueuedAttachment(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "attachmentID")
		if !ok {
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, db.MaxQueuedAttachmentBytes))
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "too_large"})
			return
		}
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		if err := database.PutQueuedAttachment(r.Context(), userID, id, digest, data); err != nil {
			writeQueueError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"id": id, "sha256": digest})
	}
}

func GetQueuedAttachment(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "attachmentID")
		if !ok {
			return
		}
		data, err := database.QueuedAttachment(r.Context(), userID, id)
		if err != nil {
			writeQueueError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	}
}

func ListQueuedMessages(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		messages, err := database.ListQueuedMessages(r.Context(), userID, q.Get("session_id"), q.Get("device_id"), q.Get("bot_id"))
		if err != nil {
			writeQueueError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
	}
}

func secondFactorOn(ctx context.Context, database *db.Database, userID string) (bool, error) {
	factor, found, err := database.SecondFactor(ctx, userID)
	return found && factor.Confirmed, err
}

func SendQueuedMessage(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, from, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID             string   `json:"id"`
			TargetDeviceID string   `json:"target_device_id"`
			BotID          string   `json:"bot_id"`
			Op             string   `json:"op"`
			Args           string   `json:"args"`
			Proof          string   `json:"proof"`
			Attachments    []string `json:"attachments"`
			OriginKind     string   `json:"origin_kind"`
			OriginBotID    string   `json:"origin_bot_id"`
			CardVersion    int64    `json:"card_version"`
			InterruptNow   bool     `json:"interrupt_now"`
		}
		if decodeJSONUpTo(w, r, &body, 3*db.MaxQueuedMessageArgs) != nil {
			return
		}
		target := strings.ToLower(strings.TrimSpace(body.TargetDeviceID))
		session := db.QueuedMessageSession([]byte(body.Args))
		if !hostIDPattern.MatchString(body.ID) || !db.ValidDeviceID(target) || session == "" ||
			!db.ValidQueuedOp(body.Op) ||
			len(body.Args) > db.MaxQueuedMessageArgs || !json.Valid([]byte(body.Args)) || strings.ContainsRune(body.Args, 0) ||
			len(body.Attachments) > db.MaxQueuedMessageAttachments {
			writeQueueError(w, db.ErrOwnerSyncInvalid)
			return
		}
		if _, err := security.VerifyHostProof(body.Proof, security.HostRequest{RequestID: body.ID, Target: target, Op: body.Op,
			Args: []byte(body.Args)}, from.JKT, time.Now(), nil); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "invalid_proof"})
			return
		}
		if from.DeviceID != target {
			on, err := secondFactorOn(r.Context(), database, userID)
			if err != nil {
				writeQueueError(w, err)
				return
			}
			if !on {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "two_factor_required"})
				return
			}
		}
		found, err := database.HostControlTarget(r.Context(), userID, target)
		switch {
		case err != nil:
			writeQueueError(w, err)
			return
		case !found.Known:
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "unknown_device"})
			return
		case !found.RemoteControl && from.DeviceID != target:
			writeJSON(w, http.StatusConflict, map[string]string{"code": "remote_control_off"})
			return
		}
		botID := strings.TrimSpace(body.BotID)
		if botID == "" {
			botID = db.QueuedMessageBotID([]byte(body.Args))
		}
		if err := database.QueueMessage(r.Context(), userID, db.QueuedMessage{
			ID: body.ID, SessionID: session, BotID: botID, TargetDeviceID: target,
			FromDeviceID: from.DeviceID, FromJKT: from.JKT,
			Op: body.Op, Args: body.Args, Proof: strings.TrimSpace(body.Proof),
			OriginKind: body.OriginKind, OriginBotID: body.OriginBotID,
			CardVersion: body.CardVersion, InterruptNow: body.InterruptNow,
		}, body.Attachments); err != nil {
			writeQueueError(w, err)
			return
		}
		realtime.wakeHost(found)
		w.WriteHeader(http.StatusAccepted)
	}
}

func (s *RealtimeService) wakeHost(target db.HostTarget) {
	connection := s.liveHostConnection(target.Connections)
	if connection == "" {
		return
	}
	if err := s.routeHost(hostRoute{Kind: hostRouteQueue, To: connection, Frame: json.RawMessage(`{"type":"host.queue"}`)}); err != nil {
		log.Printf("telling a computer about a waiting message: %v", err)
	}
}

func CancelQueuedMessage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "messageID")
		if !ok {
			return
		}
		if err := database.CancelQueuedMessage(r.Context(), userID, id); err != nil {
			writeQueueError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func WithdrawQueuedMessage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "messageID")
		if !ok {
			return
		}
		attachments, err := database.WithdrawQueuedMessage(r.Context(), userID, id)
		if err != nil {
			writeQueueError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"withdrawn": true, "attachments": attachments})
	}
}

func StopWaitingQueuedMessage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "messageID")
		if !ok {
			return
		}
		if err := database.StopWaitingQueuedMessage(r.Context(), userID, id); err != nil {
			writeQueueError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func OrderQueuedMessages(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			SessionID string   `json:"session_id"`
			IDs       []string `json:"ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if body.SessionID == "" || len(body.IDs) == 0 || len(body.IDs) > 100 {
			writeQueueError(w, db.ErrOwnerSyncInvalid)
			return
		}
		if err := database.OrderQueuedMessages(r.Context(), userID, body.SessionID, body.IDs); err != nil {
			writeQueueError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func TakeQueuedMessage(database *db.Database) http.HandlerFunc {
	return hostQueueRoute(database, func(w http.ResponseWriter, r *http.Request, userID, deviceID, id string) {
		on, err := secondFactorOn(r.Context(), database, userID)
		if err == nil {
			err = database.TakeQueuedMessage(r.Context(), userID, deviceID, id)
		}
		if err != nil {
			writeQueueError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"two_factor_verified": on})
	})
}

func HeartbeatQueuedMessage(database *db.Database) http.HandlerFunc {
	return hostQueueRoute(database, func(w http.ResponseWriter, r *http.Request, userID, deviceID, id string) {
		if err := database.HeartbeatQueuedMessage(r.Context(), userID, id, deviceID); err != nil {
			writeQueueError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func FinishQueuedMessage(database *db.Database) http.HandlerFunc {
	return hostQueueRoute(database, func(w http.ResponseWriter, r *http.Request, userID, deviceID, id string) {
		var body struct {
			Refusal string `json:"refusal"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if utf8.RuneCountInString(body.Refusal) > hostErrorMessageLimit {
			body.Refusal = string([]rune(body.Refusal)[:hostErrorMessageLimit])
		}
		if err := database.FinishQueuedMessage(r.Context(), userID, deviceID, id, body.Refusal); err != nil {
			writeQueueError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func hostQueueRoute(database *db.Database, act func(w http.ResponseWriter, r *http.Request, userID, deviceID, id string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, bound, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "messageID")
		if !ok {
			return
		}
		if bound.Client != db.SessionClientHost {
			writeQueueError(w, db.ErrOwnerSyncForbidden)
			return
		}
		act(w, r, userID, bound.DeviceID, id)
	}
}
