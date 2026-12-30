package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeAgentMessageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrOwnerAgentMessageInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrOwnerAgentMessageNotFound), errors.Is(err, db.ErrDeviceNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrDeviceRevoked):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_revoked"})
	case errors.Is(err, db.ErrDeviceNotConfirmed):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_not_confirmed"})
	case errors.Is(err, db.ErrOwnerAgentMessageWrongDevice):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
	case errors.Is(err, db.ErrOwnerAgentMessageAlreadyReplied):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "already_replied"})
	case errors.Is(err, db.ErrOwnerAgentMessageExpired):
		writeJSON(w, http.StatusGone, map[string]string{"code": "expired"})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func resolveCallerDeviceID(r *http.Request, database *db.Database, userID string, rp *RunPassContext) (string, error) {
	if rp != nil {
		return strings.ToLower(strings.TrimSpace(rp.DeviceID)), nil
	}
	if hash := currentSessionHash(r); hash != "" {
		dev, err := database.SessionDevice(r.Context(), userID, hash)
		if err != nil {
			return "", err
		}
		return strings.ToLower(strings.TrimSpace(dev)), nil
	}
	return "", nil
}

// SendOwnerAgentMessage handles POST /v1/me/agent-messages.
// Strictly enforces owner-only scope and verifies both source and target devices belong to the owner.
func SendOwnerAgentMessage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID                 string  `json:"id"`
			FromDeviceID       string  `json:"from_device_id"`
			FromConversationID string  `json:"from_conversation_id"`
			FromLabel          string  `json:"from_label"`
			ToDeviceID         string  `json:"to_device_id"`
			ToConversationID   string  `json:"to_conversation_id"`
			ToLabel            string  `json:"to_label"`
			Body               string  `json:"body"`
			ReplyToID          *string `json:"reply_to_id"`
			WaitForReply       bool    `json:"wait_for_reply"`
		}
		if decodeJSONUpTo(w, r, &body, db.MaxOwnerAgentMessageBodyBytes+maxJSONBodyBytes) != nil {
			return
		}

		callerDevice, err := resolveCallerDeviceID(r, database, userID, rp)
		if err != nil {
			writeAgentMessageError(w, err)
			return
		}
		fromDevice := strings.ToLower(strings.TrimSpace(body.FromDeviceID))
		if fromDevice == "" {
			fromDevice = callerDevice
		}
		if callerDevice != "" && fromDevice != callerDevice {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
			return
		}
		fromConv := strings.TrimSpace(body.FromConversationID)
		if fromConv == "" && rp != nil {
			fromConv = strings.TrimSpace(rp.SessionID)
		}

		msg, targetOnline, err := database.SendOwnerAgentMessage(r.Context(), userID, db.SendOwnerAgentMessageInput{
			ID:                 body.ID,
			FromDeviceID:       fromDevice,
			FromConversationID: fromConv,
			FromLabel:          body.FromLabel,
			ToDeviceID:         body.ToDeviceID,
			ToConversationID:   body.ToConversationID,
			ToLabel:            body.ToLabel,
			Body:               body.Body,
			ReplyToID:          body.ReplyToID,
			WaitForReply:       body.WaitForReply,
		})
		if err != nil {
			writeAgentMessageError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{
			"message":       msg,
			"target_online": targetOnline,
		})
	}
}

// ListOwnerAgentMessages handles GET /v1/me/agent-messages.
// Supports polling pending messages for a device (`pending=1`, optional `claim=1`) or listing history/by-id.
func ListOwnerAgentMessages(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		pending := q.Get("pending") == "1" || strings.EqualFold(q.Get("pending"), "true")
		claim := q.Get("claim") == "1" || strings.EqualFold(q.Get("claim"), "true")

		if pending {
			callerDevice, err := resolveCallerDeviceID(r, database, userID, rp)
			if err != nil {
				writeAgentMessageError(w, err)
				return
			}
			targetDevice := strings.ToLower(strings.TrimSpace(q.Get("to_device_id")))
			if targetDevice == "" {
				targetDevice = callerDevice
			}
			if claim && callerDevice != "" && targetDevice != callerDevice {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
				return
			}
			items, err := database.PollPendingOwnerAgentMessages(r.Context(), userID, targetDevice, claim, limit)
			if err != nil {
				writeAgentMessageError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"messages": items})
			return
		}

		items, err := database.ListOwnerAgentMessages(r.Context(), userID, db.ListOwnerAgentMessagesFilter{
			ID:             q.Get("id"),
			FromDeviceID:   q.Get("from_device_id"),
			ToDeviceID:     q.Get("to_device_id"),
			ConversationID: q.Get("conversation_id"),
			Status:         q.Get("status"),
			Limit:          limit,
		})
		if err != nil {
			writeAgentMessageError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"messages": items})
	}
}

// ReplyOwnerAgentMessage handles POST /v1/me/agent-messages/{id}/reply.
func ReplyOwnerAgentMessage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		messageID := strings.TrimSpace(chi.URLParam(r, "id"))
		if messageID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		var body struct {
			ReplyBody string `json:"reply_body"`
			Status    string `json:"status"`
			DeviceID  string `json:"device_id"`
		}
		if decodeJSONUpTo(w, r, &body, db.MaxOwnerAgentMessageBodyBytes+maxJSONBodyBytes) != nil {
			return
		}
		callerDevice, err := resolveCallerDeviceID(r, database, userID, rp)
		if err != nil {
			writeAgentMessageError(w, err)
			return
		}
		responder := strings.ToLower(strings.TrimSpace(body.DeviceID))
		if responder == "" {
			responder = callerDevice
		}
		if callerDevice != "" && responder != callerDevice {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
			return
		}

		updated, err := database.ReplyOwnerAgentMessage(r.Context(), userID, messageID, responder, db.ReplyOwnerAgentMessageInput{
			ReplyBody: body.ReplyBody,
			Status:    body.Status,
		})
		if err != nil {
			writeAgentMessageError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"message": updated})
	}
}
