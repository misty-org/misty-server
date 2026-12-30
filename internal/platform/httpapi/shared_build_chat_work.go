package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	sharedChatActionLimit  = 72 << 10
	sharedChatLiveLimit    = 128 << 10
	sharedPreviewBodyLimit = 14 << 10
)

var (
	sharedPreviewIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	sharedPreviewMethods   = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}
	// The rest of what a browser sends, its cookies for Misty and its sign-in above all, never reaches the app in the chat.
	sharedPreviewHeaders = map[string]bool{
		"accept": true, "accept-language": true, "content-type": true, "range": true, "if-none-match": true,
		"if-modified-since": true, "x-requested-with": true, "cookie": true, "next-action": true, "rsc": true,
	}
)

// chatComputer is the device a request comes from, when it is the background program of one of the owner's computers.
func chatComputer(w http.ResponseWriter, r *http.Request, database *db.Database, userID string) (string, bool) {
	bound, err := database.SessionBinding(r.Context(), userID, currentSessionHash(r))
	if err != nil {
		writeSharedBuildChatError(w, err)
		return "", false
	}
	if bound.Client != db.SessionClientHost || bound.DeviceID == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"code":    "computer_required",
			"message": "Only the computer the chat runs on can do this.",
		})
		return "", false
	}
	return bound.DeviceID, true
}

type sharedChatCall struct {
	w                 http.ResponseWriter
	r                 *http.Request
	userID, sessionID string
}

func (c sharedChatCall) answer(value any, err error) {
	if err != nil {
		writeSharedBuildChatError(c.w, err)
		return
	}
	c.w.Header().Set("Cache-Control", "no-store")
	if value == nil {
		c.w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(c.w, http.StatusOK, value)
}

// sharedChat lets a signed-in person through, never an agent's pass. Who they are to the chat is checked in the store.
func sharedChat(database *db.Database, handle func(sharedChatCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		handle(sharedChatCall{w: w, r: r, userID: userID, sessionID: sessionID})
	}
}

// SharedBuildChatTogether answers with who is here, who did what and what waits.
func SharedBuildChatTogether(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		together, err := database.SharedBuildChatTogether(c.r.Context(), c.userID, c.sessionID)
		if err != nil {
			c.answer(nil, err)
			return
		}
		c.answer(together, nil)
	})
}

// HereInSharedBuildChat keeps the person shown as here, and as typing.
func HereInSharedBuildChat(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		var body struct {
			Here   bool `json:"here"`
			Typing bool `json:"typing"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, maxJSONBodyBytes) != nil {
			return
		}
		c.answer(nil, database.HereInSharedBuildChat(c.r.Context(), c.userID, c.sessionID, body.Here, body.Typing))
	})
}

// ActInSharedBuildChat writes down a message, a steer, a stop or an answer for the owner's computer.
func ActInSharedBuildChat(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		var body struct {
			ID        string          `json:"id"`
			Kind      string          `json:"kind"`
			RequestID string          `json:"request_id"`
			Body      json.RawMessage `json:"body"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, sharedChatActionLimit) != nil {
			return
		}
		action, err := database.ActInSharedBuildChat(c.r.Context(), c.userID, c.sessionID,
			db.SharedBuildChatAction{ID: body.ID, Kind: body.Kind, RequestID: body.RequestID, Body: body.Body})
		if err != nil {
			c.answer(nil, err)
			return
		}
		c.answer(action, nil)
	})
}

// PutSharedBuildChatMachine is the owner's computer saying whether a chat still runs on a computer of its own there.
func PutSharedBuildChatMachine(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		device, ok := chatComputer(c.w, c.r, database, c.userID)
		if !ok {
			return
		}
		var body struct {
			InMachine bool `json:"in_machine"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, maxJSONBodyBytes) != nil {
			return
		}
		c.answer(nil, database.SetSharedBuildChatMachine(c.r.Context(), c.userID, c.sessionID, device, body.InMachine))
	})
}

// PutSharedBuildChatLive is the owner's computer saying what the others may see besides the turns.
func PutSharedBuildChatLive(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		device, ok := chatComputer(c.w, c.r, database, c.userID)
		if !ok {
			return
		}
		var body struct {
			Live json.RawMessage `json:"live"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, sharedChatLiveLimit) != nil {
			return
		}
		c.answer(nil, database.SetSharedBuildChatLive(c.r.Context(), c.userID, c.sessionID, device, body.Live))
	})
}

// ListSharedBuildChatActions is what waits for this one of the owner's computers, in every chat of theirs.
func ListSharedBuildChatActions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		device, ok := chatComputer(w, r, database, userID)
		if !ok {
			return
		}
		actions, err := database.WaitingSharedBuildChatActions(r.Context(), userID, device)
		if err != nil {
			writeSharedBuildChatError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"actions": actions})
	}
}

// FinishSharedBuildChatAction is the owner's computer saying what came of an action.
func FinishSharedBuildChatAction(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		device, ok := chatComputer(c.w, c.r, database, c.userID)
		if !ok {
			return
		}
		var body struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
			TurnID string `json:"turn_id"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, maxJSONBodyBytes) != nil {
			return
		}
		c.answer(nil, database.FinishSharedBuildChatAction(c.r.Context(), c.userID, c.sessionID, device,
			chi.URLParam(c.r, "actionID"), body.State, body.Reason, body.TurnID))
	})
}

// AskSharedBuildChatPreview passes one request of a person's Misty on to the app that a chat previews, and its answer
// back. There is no address for it: only someone the chat is shared with gets here, signed in, and the owner's computer
// checks them, the chat and the preview again before it asks the app inside the chat's own computer.
func AskSharedBuildChatPreview(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		var body struct {
			RequestID string            `json:"request_id"`
			PreviewID string            `json:"preview_id"`
			Method    string            `json:"method"`
			Path      string            `json:"path"`
			Headers   map[string]string `json:"headers"`
			// Base64.
			Body string `json:"body"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, sharedPreviewBodyLimit) != nil {
			return
		}
		if !hostIDPattern.MatchString(body.RequestID) || !sharedPreviewIDPattern.MatchString(body.PreviewID) ||
			!sharedPreviewMethods[body.Method] || !strings.HasPrefix(body.Path, "/") || strings.HasPrefix(body.Path, "//") ||
			strings.ContainsAny(body.Path, "\r\n\x00") {
			c.answer(nil, db.ErrSharedBuildChatInvalid)
			return
		}
		headers := map[string]string{}
		for name, value := range body.Headers {
			if name = strings.ToLower(name); sharedPreviewHeaders[name] && !strings.ContainsAny(value, "\r\n\x00") {
				headers[name] = value
			}
		}
		owner, device, err := database.SharedBuildChatPreviewHost(c.r.Context(), c.userID, c.sessionID)
		if err != nil {
			c.answer(nil, err)
			return
		}
		args, err := json.Marshal(map[string]any{
			"conversation": c.sessionID, "user_id": c.userID, "preview_id": body.PreviewID, "method": body.Method,
			"path": body.Path, "headers": headers, "body": body.Body,
		})
		if err != nil {
			c.answer(nil, err)
			return
		}
		control, latest := http.NewResponseController(c.w), time.Now().Add(hostRequestTTL+hostAskWriteTimeout)
		_ = control.SetReadDeadline(latest)
		_ = control.SetWriteDeadline(latest)
		result, failure, err := realtime.askForSharedChat(c.r.Context(), security.SessionPublicID(accounts.SessionID(c.r)), owner,
			device, body.RequestID, args)
		switch {
		case errors.Is(err, errAskerGone):
		case errors.Is(err, errAskSignedOut):
			writeJSON(c.w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
		case err != nil:
			writeServerStopping(c.w)
		case failure != nil:
			writeJSON(c.w, http.StatusBadGateway, map[string]string{"code": failure.Code, "message": failure.Message})
		default:
			c.w.Header().Set("Content-Type", "application/json")
			c.w.Header().Set("Cache-Control", "no-store")
			c.w.WriteHeader(http.StatusOK)
			_, _ = c.w.Write(result)
		}
	})
}

// askForSharedChat asks a computer of the chat's owner for someone else. It is a frame of its own, so nothing that takes
// the owner's own requests ever sees it, and it carries no proof of a device of theirs.
func (s *RealtimeService) askForSharedChat(ctx context.Context, asker, ownerID, device, requestID string, args []byte) (json.RawMessage, *hostError, error) {
	if len(args) > hostArgsLimit {
		return nil, &hostError{Code: "too_large"}, nil
	}
	client := &RealtimeClient{UserID: ownerID, SessionID: asker}
	return s.askWith(ctx, client, requestID, func() {
		if !s.hosts.allowSharedChat(asker) {
			s.refuseHostRequest(client, requestID, "rate_limited")
			return
		}
		if code := s.hosts.ask(client.ConnectionID, requestID, s.hostTimedOut); code != "" {
			s.refuseHostRequest(client, requestID, code)
			return
		}
		lookup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		found, err := s.hosts.target(lookup, ownerID, device)
		if err != nil {
			log.Printf("finding the computer of a shared chat for user %s: %v", ownerID, err)
			s.hosts.forgetAsked(client.ConnectionID, requestID)
			s.refuseHostRequest(client, requestID, "internal_error")
			return
		}
		connection := ""
		if found.Known {
			connection = s.liveHostConnection(found.Connections)
		}
		if connection == "" {
			s.hosts.forgetAsked(client.ConnectionID, requestID)
			s.hostUnavailable(client, requestID, "asleep")
			return
		}
		forwarded, err := relayJSON(map[string]any{
			"type": "host.shared_chat", "request_id": requestID, "op": "preview", "args": json.RawMessage(args),
			"sent_at": time.Now().UTC().Format(time.RFC3339Nano),
		})
		if err == nil {
			err = s.routeHost(hostRoute{Kind: hostRouteAsk, To: connection, From: client.ConnectionID, ID: requestID, Frame: forwarded})
		}
		if err != nil {
			s.hosts.forgetAsked(client.ConnectionID, requestID)
			code := "internal_error"
			if errors.Is(err, db.ErrHostControlTooLarge) {
				code = "too_large"
			}
			s.refuseHostRequest(client, requestID, code)
		}
	})
}

// HandOverSharedBuildChat tells someone the chat is shared with that it is theirs to carry on with, in their own copy.
func HandOverSharedBuildChat(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		var body struct {
			UserID string `json:"user_id"`
			On     bool   `json:"on"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, maxJSONBodyBytes) != nil {
			return
		}
		state, err := database.HandOverSharedBuildChat(c.r.Context(), c.userID, c.sessionID, body.UserID, body.On)
		if err != nil {
			c.answer(nil, err)
			return
		}
		c.answer(state, nil)
	})
}
