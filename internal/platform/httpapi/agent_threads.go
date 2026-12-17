package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const (
	agentThreadBodyLimit  = 64 << 10
	agentMessageBodyLimit = 128 << 10
	agentTurnBodyLimit    = 6 << 20
	agentSessionBodyLimit = 384 << 10
	agentImportBodyLimit  = 24 << 20
)

type AgentThreadService struct {
	database *db.Database
	realtime *RealtimeService
	store    LibraryObjectStore
}

func NewAgentThreadService(database *db.Database, realtime *RealtimeService, store LibraryObjectStore) *AgentThreadService {
	return &AgentThreadService{database: database, realtime: realtime, store: store}
}

func addAgentThreadRoutePolicies(policies map[string]RateLimitPolicy) {
	for _, action := range []string{"review", "consent", "address"} {
		policies["POST /calls/{room}/agent/"+action] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	}
	for _, route := range []string{"POST /personal/agents", "PUT /personal/agents/{id}", "POST /personal/agents/{id}/publish", "POST /spaces/{spaceID}/agent-installations", "POST /spaces/{spaceID}/agent-installations/{id}"} {
		policies[route] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	}
	thread := "/spaces/{spaceID}/conversations/{id}/agent-threads/{id}"
	policies["POST /spaces/{spaceID}/messages/{id}/agent-runs"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["GET /spaces/{spaceID}/agent-destinations"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST /spaces/{spaceID}/conversations/{id}/messages/{id}/agent-runs"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["GET /spaces/{spaceID}/conversations/{id}/agent-destinations"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST "+thread+"/handoff"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST "+thread+"/messages"] = RateLimitPolicy{Limit: 60, Window: time.Minute}
	policies["POST "+thread+"/environment/resolve"] = RateLimitPolicy{Limit: 60, Window: time.Minute}
	policies["PUT "+thread+"/environment"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST "+thread+"/comments"] = RateLimitPolicy{Limit: 60, Window: time.Minute}
	policies["POST "+thread+"/turns"] = RateLimitPolicy{Limit: 60, Window: time.Minute}
	policies["PATCH "+thread+"/turns/{id}"] = RateLimitPolicy{Limit: 240, Window: time.Minute}
	policies["POST "+thread+"/lease"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST "+thread+"/moves"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST "+thread+"/project"] = RateLimitPolicy{Limit: 10, Window: time.Minute}
	policies["POST "+thread+"/read"] = RateLimitPolicy{Limit: 120, Window: time.Minute}
	policies["PUT "+thread+"/pinned"] = RateLimitPolicy{Limit: 120, Window: time.Minute}
	policies["DELETE "+thread+"/pinned"] = RateLimitPolicy{Limit: 120, Window: time.Minute}
	policies["POST "+thread+"/chunks/missing"] = RateLimitPolicy{Limit: 120, Window: time.Minute}
	policies["PUT "+thread+"/chunks/{id}"] = RateLimitPolicy{Limit: 1200, Window: time.Minute}
	policies["GET "+thread+"/chunks/{id}"] = RateLimitPolicy{Limit: 1200, Window: time.Minute}
	policies["PUT "+thread+"/folder"] = RateLimitPolicy{Limit: 60, Window: time.Minute}
	policies["POST "+thread+"/import"] = RateLimitPolicy{Limit: 120, Window: time.Minute}
	policies["POST "+thread+"/import/lease"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
	policies["POST "+thread+"/import/done"] = RateLimitPolicy{Limit: 30, Window: time.Minute}
}

func (s *AgentThreadService) connections() db.AgentConnections {
	if s.realtime == nil {
		return nil
	}
	return s.realtime
}

func writeAgentThreadError(w http.ResponseWriter, err error) {
	var stale db.AgentSessionStaleError
	var folderStale db.AgentFolderStaleError
	var missing db.AgentChunksMissingError
	switch {
	case errors.As(err, &stale):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "version_conflict", "version": stale.Version})
	case errors.Is(err, db.ErrAgentRequestStale):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "stale_request"})
	case errors.Is(err, db.ErrAgentNotRunner):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_runner"})
	case errors.Is(err, db.ErrAgentTurnStored):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "turn_exists"})
	case errors.Is(err, db.ErrAgentThreadBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "busy"})
	case errors.Is(err, db.ErrAgentNotNext):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_next"})
	case errors.Is(err, db.ErrAgentNoConnection):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "connection_required"})
	case errors.Is(err, db.ErrAgentSenderOnline):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "sender_online"})
	case errors.Is(err, db.ErrAgentMainThread):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "main_thread"})
	case errors.Is(err, db.ErrAgentImporting):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "importing"})
	case errors.Is(err, db.ErrAgentNotImporting):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_importing"})
	case errors.Is(err, db.ErrAgentFolderExists):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "folder_exists"})
	case errors.As(err, &folderStale):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "version_conflict", "version": folderStale.Version})
	case errors.As(err, &missing):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "chunks_missing", "missing": missing.Missing})
	case errors.Is(err, db.ErrAgentNoFolder):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "no_folder"})
	case errors.Is(err, db.ErrSpaceLimit):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "limit_reached"})
	case errors.Is(err, db.ErrRemoteControlOff):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "remote_control_off"})
	case errors.Is(err, db.ErrChannelHostingOff):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "hosting_off"})
	case errors.Is(err, db.ErrAgentEngineNotReady):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "engine_not_ready"})
	case errors.Is(err, db.ErrAgentOtherDevice):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "other_device"})
	case errors.Is(err, db.ErrAgentTargetAwake):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "target_awake"})
	case errors.Is(err, db.ErrDeviceNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "unknown_device"})
	default:
		writeProjectError(w, err)
	}
}

type agentThreadPlace struct {
	userID, spaceID, conversationID, threadID string
}

func (s *AgentThreadService) place(w http.ResponseWriter, r *http.Request) (agentThreadPlace, bool) {
	userID, ok := authenticatedUser(w, r, s.database)
	if !ok {
		return agentThreadPlace{}, false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return agentThreadPlace{userID: userID, spaceID: chi.URLParam(r, "spaceID"),
		conversationID: chi.URLParam(r, "conversationID"), threadID: chi.URLParam(r, "threadID")}, true
}

type agentBody struct {
	Body json.RawMessage `json:"body"`
}

func (b agentBody) present() bool { return len(b.Body) > 0 }

func (s *AgentThreadService) Threads() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			threads, err := s.database.AgentThreads(r.Context(), at.userID, at.spaceID, at.conversationID)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
			return
		}
		var body struct {
			Title    *string  `json:"title"`
			Open     bool     `json:"open"`
			Imported bool     `json:"imported"`
			Members  []string `json:"members"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentThreadBodyLimit); err != nil {
			return
		}
		in := db.AgentThreadInput{
			Open:           body.Open,
			Imported:       body.Imported,
			Members:        body.Members,
			Title:          body.Title,
			IdempotencyKey: r.Header.Get("Idempotency-Key"),
		}
		thread, err := s.database.CreateAgentThread(r.Context(), at.userID, at.spaceID, at.conversationID, in)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, thread)
	}
}

func (s *AgentThreadService) Thread() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodDelete {
			connectionID, chunkKeys, err := s.database.RemoveAgentThread(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			s.deleteChunkObjects(r.Context(), chunkKeys)
			if connectionID != "" {
				s.realtime.dropAgentLease(connectionID, at.threadID)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			Title *string `json:"title"`
			Open  *bool   `json:"open"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentThreadBodyLimit); err != nil {
			return
		}
		patch := db.AgentThreadPatch{Open: body.Open, Title: body.Title}
		thread, err := s.database.UpdateAgentThread(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, patch)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		s.realtime.forgetThreadReaders(at.threadID)
		writeJSON(w, http.StatusOK, thread)
	}
}

func (s *AgentThreadService) Member() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		thread, err := s.database.SetAgentThreadMember(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			chi.URLParam(r, "userID"), r.Method == http.MethodPut)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		s.realtime.forgetThreadReaders(at.threadID)
		writeJSON(w, http.StatusOK, thread)
	}
}

func (s *AgentThreadService) Messages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			before, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("before")), 10, 64)
			if err != nil || before < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
				return
			}
			limit, err := strconv.Atoi(defaultZero(r.URL.Query().Get("limit")))
			if err != nil || limit < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
				return
			}
			messages, err := s.database.AgentThreadMessages(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, before, limit)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
			return
		}
		var body struct {
			agentBody
			ClientNonce         string `json:"client_nonce"`
			ConnectionID        string `json:"connection_id"`
			HostOnly            bool   `json:"host_only"`
			EnvironmentRevision int64  `json:"environment_revision"`
			Target              string `json:"target_device_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentMessageBodyLimit); err != nil {
			return
		}
		if !body.present() {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		send := db.AgentSend{EnvironmentRevision: body.EnvironmentRevision, Body: body.Body, ClientNonce: body.ClientNonce, ConnectionID: body.ConnectionID, Target: body.Target, HostOnly: body.HostOnly}
		if body.Target != "" {
			if send.SenderDevice, ok = sessionDevice(w, r, s.database, at.userID); !ok {
				return
			}
		}
		sent, err := s.database.SendAgentThreadMessage(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			send, s.connections())
		s.writeSent(w, at.threadID, body.ConnectionID, sent, err)
	}
}

func (s *AgentThreadService) writeSent(w http.ResponseWriter, threadID, connectionID string, sent db.AgentSent, err error) {
	if err != nil {
		writeAgentThreadError(w, err)
		return
	}
	if sent.Lease {
		s.realtime.holdAgentLease(connectionID, threadID)
	}
	status := http.StatusCreated
	if sent.Queued != nil {
		status = http.StatusAccepted
	}
	writeJSON(w, status, sent)
}

type agentTurnBody struct {
	agentBody
	TurnNonce    string     `json:"turn_nonce"`
	ConnectionID string     `json:"connection_id"`
	ReplyTo      string     `json:"reply_to"`
	Done         bool       `json:"done"`
	Outcome      string     `json:"outcome"`
	LimitedUntil *time.Time `json:"limited_until"`
}

func (s *AgentThreadService) Turns() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body agentTurnBody
		if err := decodeJSONUpTo(w, r, &body, agentTurnBodyLimit); err != nil {
			return
		}
		if !body.present() {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		in := db.AgentTurn{Body: body.Body, TurnNonce: body.TurnNonce, ConnectionID: body.ConnectionID,
			ReplyTo: body.ReplyTo, Done: body.Done, Outcome: body.Outcome, LimitedUntil: body.LimitedUntil}
		fields := push.Fields{Space: at.spaceID, Channel: at.conversationID, Thread: at.threadID}
		if !in.Done {
			if notice, e := push.New(push.TurnWaiting, fields); e == nil {
				in.WaitingNotice = notice
			}
		} else {
			if notice, e := push.New(push.TurnFinished, fields); e == nil {
				in.FinishedNotice = notice
			}
			if notice, e := push.New(push.TurnStopped, fields); e == nil {
				in.StoppedNotice = notice
			}
		}
		var turn *db.AgentThreadMessage
		var released bool
		var err error
		status := http.StatusCreated
		if turnID := chi.URLParam(r, "messageID"); turnID != "" {
			status = http.StatusOK
			turn, released, err = s.database.UpdateAgentTurn(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, turnID, in)
		} else {
			turn, released, err = s.database.PostAgentTurn(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, in)
		}
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if released {
			s.realtime.dropAgentLease(body.ConnectionID, at.threadID)
		}
		writeJSON(w, status, map[string]any{"message": turn, "lease": !released})
	}
}

func (s *AgentThreadService) Release() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			ConnectionID string `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
			return
		}
		if err := s.database.ReleaseHeldAgentLease(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, body.ConnectionID); err != nil {
			writeAgentThreadError(w, err)
			return
		}
		s.realtime.dropAgentLease(body.ConnectionID, at.threadID)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *AgentThreadService) Session() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			session, err := s.database.AgentThreadSession(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, session)
			return
		}
		var body struct {
			agentBody
			Version      *int64 `json:"version"`
			Expected     *int64 `json:"expected"`
			ConnectionID string `json:"connection_id"`
		}
		if err := decodeJSONUpTo(w, r, &body, agentSessionBodyLimit); err != nil {
			return
		}
		if !body.present() || body.Version == nil || body.Expected == nil {
			writeAgentThreadError(w, db.ErrSpaceInvalid)
			return
		}
		version, err := s.database.PutAgentThreadSession(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID,
			db.AgentSessionWrite{Body: body.Body, Version: *body.Version, Expected: *body.Expected, ConnectionID: body.ConnectionID})
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int64{"version": version})
	}
}

func (s *AgentThreadService) Lifecycle() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		at, ok := s.place(w, r)
		if !ok {
			return
		}
		var body struct {
			Settled         *bool   `json:"settled"`
			Archived        *bool   `json:"archived"`
			SnoozedUntil    *string `json:"snoozed_until"`
			ClearSnooze     bool    `json:"clear_snooze"`
			GroupName       *string `json:"group_name"`
			ClearGroup      bool    `json:"clear_group"`
			ExpectedLastSeq *int64  `json:"expected_last_seq"`
		}
		if err := decodeJSONUpTo(w, r, &body, 4096); err != nil {
			return
		}
		patch := db.AgentThreadLifecyclePatch{
			Archived:        body.Archived,
			Settled:         body.Settled,
			ClearSnooze:     body.ClearSnooze,
			GroupName:       body.GroupName,
			ClearGroup:      body.ClearGroup,
			ExpectedLastSeq: body.ExpectedLastSeq,
		}
		if body.SnoozedUntil != nil {
			if *body.SnoozedUntil == "" {
				patch.ClearSnooze = true
			} else {
				parsed, err := time.Parse(time.RFC3339, *body.SnoozedUntil)
				if err != nil {
					writeAgentThreadError(w, db.ErrSpaceInvalid)
					return
				}
				patch.SnoozedUntil = &parsed
			}
		}
		out, err := s.database.SetAgentThreadLifecycle(r.Context(), at.userID, at.spaceID, at.conversationID, at.threadID, patch)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}
