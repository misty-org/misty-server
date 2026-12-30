package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	// maxSharedCreateBytes fits the chats somebody brings into a new shared workspace.
	maxSharedCreateBytes = 32 << 20
	maxSharedTurnBytes   = 1 << 20
)

// SharedWorkspaces are the projects a Space's people work in together. Mutating routes stay
// human-only; read-only chat/turn inspection may be reached with a RunPass only when explicitly
// opened in runRoutes and permitted by Space membership + the Space's Work permission document.
type SharedWorkspaces struct {
	database *db.Database
	realtime *RealtimeService
}

func NewSharedWorkspaces(database *db.Database, realtime *RealtimeService) *SharedWorkspaces {
	return &SharedWorkspaces{database: database, realtime: realtime}
}

// sharedCall is who asks about which shared workspace.
type sharedCall struct {
	w                   http.ResponseWriter
	r                   *http.Request
	userID, spaceID, id string
	rp                  *RunPassContext
}

func (s *SharedWorkspaces) route(handle func(sharedCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, s.database)
		if ok {
			handle(sharedCall{w: w, r: r, userID: userID, spaceID: chi.URLParam(r, "spaceID"), id: chi.URLParam(r, "workspaceID")})
		}
	}
}

// readRoute permits read-only shared workspace inspection for both human owners and capability-limited
// run passes that already cleared RunPassMiddleware (Space Work read permission document).
func (s *SharedWorkspaces) readRoute(handle func(sharedCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if !RunPassAllowsSpace(rp, spaceID) {
			writeRunDecisionError(w, db.ErrSpaceForbidden)
			return
		}
		handle(sharedCall{w: w, r: r, userID: userID, spaceID: spaceID, id: chi.URLParam(r, "workspaceID"), rp: rp})
	}
}

// computer is a route only the computer behind this session may use, for itself.
func (s *SharedWorkspaces) computer(handle func(c sharedCall, deviceID string)) http.HandlerFunc {
	return s.route(func(c sharedCall) {
		if deviceID, ok := sessionDevice(c.w, c.r, s.database, c.userID); ok {
			handle(c, deviceID)
		}
	})
}

func (c sharedCall) answer(status int, value any, err error) {
	var alreadyAnswered *db.SharedAlreadyAnsweredError
	switch {
	case errors.As(err, &alreadyAnswered):
		writeJSON(c.w, http.StatusConflict, map[string]string{
			"code":                "already_answered",
			"answered_by_user_id": alreadyAnswered.AnsweredByUserID,
			"answered_by_name":    alreadyAnswered.AnsweredByName,
			"message":             alreadyAnswered.Error(),
		})
	case errors.Is(err, db.ErrSharedSenderOffline):
		writeJSON(c.w, http.StatusConflict, map[string]string{
			"code":    "sender_offline",
			"message": "The sender's computer is offline.",
		})
	case errors.Is(err, db.ErrSharedTeammateAnswersOff):
		writeJSON(c.w, http.StatusForbidden, map[string]string{
			"code":    "teammate_answers_disabled",
			"message": "Only the sender can answer questions in this workspace.",
		})
	case errors.Is(err, db.ErrSharedOnlySenderCanAnswer):
		writeJSON(c.w, http.StatusForbidden, map[string]string{
			"code":    "only_sender_can_answer",
			"message": "Only the sender can answer this request.",
		})
	case errors.Is(err, db.ErrSharedAnswerSecret):
		writeJSON(c.w, http.StatusBadRequest, map[string]string{
			"code":    "secret_in_answer",
			"message": "Answers cannot contain secrets or credentials.",
		})
	case errors.Is(err, db.ErrSharedNotReady):
		writeJSON(c.w, http.StatusConflict, map[string]string{"code": "not_ready"})
	case errors.Is(err, db.ErrSharedTurnOver):
		writeJSON(c.w, http.StatusConflict, map[string]string{
			"code":    "turn_over",
			"message": "This turn is no longer running.",
		})
	case errors.Is(err, db.ErrSharedConflict):
		writeJSON(c.w, http.StatusConflict, map[string]string{"code": "conflict"})
	case errors.Is(err, db.ErrSharedQueueFull):
		writeJSON(c.w, http.StatusConflict, map[string]string{"code": "queue_full"})
	case errors.Is(err, db.ErrDeviceNotConfirmed):
		writeJSON(c.w, http.StatusForbidden, map[string]string{"code": "device_not_confirmed"})
	case err != nil:
		writeSpaceError(c.w, err)
	case value == nil:
		c.w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(c.w, status, value)
	}
}

func (c sharedCall) decode(into any, limit int64) bool {
	return decodeJSONUpTo(c.w, c.r, into, limit) == nil
}

func (s *SharedWorkspaces) List() http.HandlerFunc {
	return s.readRoute(func(c sharedCall) {
		all, err := s.database.SharedWorkspaces(c.r.Context(), c.userID, c.spaceID)
		c.answer(http.StatusOK, map[string]any{"workspaces": all}, err)
	})
}

func (s *SharedWorkspaces) Get() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		one, err := s.database.SharedWorkspace(c.r.Context(), c.userID, c.spaceID, c.id)
		c.answer(http.StatusOK, one, err)
	})
}

func (s *SharedWorkspaces) Create() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body db.NewSharedWorkspace
		if !c.decode(&body, maxSharedCreateBytes) {
			return
		}
		made, err := s.database.CreateSharedWorkspace(c.r.Context(), c.userID, c.spaceID, body)
		c.answer(http.StatusCreated, made, err)
	})
}

func (s *SharedWorkspaces) Change() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body db.SharedWorkspaceChange
		if !c.decode(&body, 128<<10) {
			return
		}
		changed, err := s.database.ChangeSharedWorkspace(c.r.Context(), c.userID, c.spaceID, c.id, body)
		c.answer(http.StatusOK, changed, err)
	})
}

func (s *SharedWorkspaces) Join() http.HandlerFunc {
	return s.computer(func(c sharedCall, deviceID string) {
		var body db.SharedProgress
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		joined, err := s.database.JoinShared(c.r.Context(), c.userID, c.spaceID, c.id, deviceID, body)
		c.answer(http.StatusOK, joined, err)
	})
}

func (s *SharedWorkspaces) Leave() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		c.answer(0, nil, s.database.LeaveShared(c.r.Context(), c.userID, c.spaceID, c.id))
	})
}

func (s *SharedWorkspaces) SetQuestionSharing() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			AllowTeammateAnswers bool `json:"allow_teammate_answers"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		updated, err := s.database.SetSharedQuestionSharing(c.r.Context(), c.userID, c.spaceID, c.id, body.AllowTeammateAnswers)
		c.answer(http.StatusOK, updated, err)
	})
}

func (s *SharedWorkspaces) AnswerQuestion() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			Answer json.RawMessage `json:"answer"`
		}
		if !c.decode(&body, 128<<10) {
			return
		}
		answered, err := s.database.AnswerSharedQuestion(
			c.r.Context(),
			c.userID,
			c.spaceID,
			c.id,
			chi.URLParam(c.r, "turnID"),
			chi.URLParam(c.r, "requestID"),
			body.Answer,
		)
		c.answer(http.StatusOK, answered, err)
	})
}

func (s *SharedWorkspaces) Chats() http.HandlerFunc {
	return s.readRoute(func(c sharedCall) {
		chats, err := s.database.SharedChats(c.r.Context(), c.userID, c.spaceID, c.id)
		c.answer(http.StatusOK, map[string]any{"chats": chats}, err)
	})
}

func (s *SharedWorkspaces) StartChat() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		chat, err := s.database.StartSharedChat(c.r.Context(), c.userID, c.spaceID, c.id, body.ID, body.Title)
		c.answer(http.StatusCreated, chat, err)
	})
}

func (s *SharedWorkspaces) Turns() http.HandlerFunc {
	return s.readRoute(func(c sharedCall) {
		query := c.r.URL.Query()
		var after *int64
		if raw := query.Get("after_change"); raw != "" {
			change, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				c.answer(0, nil, db.ErrSpaceInvalid)
				return
			}
			after = &change
		}
		limit, _ := strconv.Atoi(query.Get("limit"))
		turns, more, err := s.database.SharedTurns(c.r.Context(), c.userID, c.spaceID, c.id, chi.URLParam(c.r, "chatID"), query.Get("before"), after, limit)
		if err == nil && c.rp != nil && c.rp.Run != nil {
			err = s.database.NoteRunOutside(c.r.Context(), c.rp.Run.RootRunID)
		}
		c.answer(http.StatusOK, map[string]any{"turns": turns, "has_more": more}, err)
	})
}

func (s *SharedWorkspaces) Queue() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		turns, err := s.database.SharedQueue(c.r.Context(), c.userID, c.spaceID, c.id)
		c.answer(http.StatusOK, map[string]any{"turns": turns}, err)
	})
}

func (s *SharedWorkspaces) Order() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			TurnIDs []string `json:"turn_ids"`
		}
		if !c.decode(&body, 64<<10) {
			return
		}
		c.answer(0, nil, s.database.OrderSharedQueue(c.r.Context(), c.userID, c.spaceID, c.id, body.TurnIDs))
	})
}

// Ask puts a message in the queue. The workspace says which agent runs it, so engine_id is only what the app showed.
func (s *SharedWorkspaces) Ask() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body db.SharedAskInput
		if !c.decode(&body, 512<<10) {
			return
		}
		turn, err := s.database.AskSharedTurn(c.r.Context(), c.userID, c.spaceID, c.id, body)
		c.answer(http.StatusCreated, turn, err)
	})
}

func (s *SharedWorkspaces) Cancel() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		c.answer(0, nil, s.database.CancelShared(c.r.Context(), c.userID, c.spaceID, c.id, chi.URLParam(c.r, "turnID")))
	})
}

func (s *SharedWorkspaces) Next() http.HandlerFunc {
	return s.computer(func(c sharedCall, deviceID string) {
		var body struct {
			DeviceID string `json:"device_id"`
		}
		if !c.decode(&body, maxJSONBodyBytes) {
			return
		}
		if body.DeviceID != deviceID {
			writeJSON(c.w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
			return
		}
		turn, err := s.database.NextShared(c.r.Context(), c.userID, c.spaceID, c.id, deviceID)
		if err != nil || turn == nil {
			c.answer(0, nil, err)
			return
		}
		c.answer(http.StatusOK, turn, nil)
	})
}

func (s *SharedWorkspaces) Keep() http.HandlerFunc {
	return s.computer(func(c sharedCall, deviceID string) {
		var body struct {
			DeliveredRequestIDs []string `json:"delivered_request_ids"`
		}
		if c.r.Body != nil {
			c.r.Body = http.MaxBytesReader(c.w, c.r.Body, maxJSONBodyBytes)
			dec := json.NewDecoder(c.r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&body); err != nil {
				if !errors.Is(err, io.EOF) {
					_ = rejectInvalidJSON(c.w)
					return
				}
			} else if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
				_ = rejectInvalidJSON(c.w)
				return
			}
		}
		word, err := s.database.KeepSharedTurn(c.r.Context(), c.userID, c.spaceID, c.id, deviceID, chi.URLParam(c.r, "turnID"), body.DeliveredRequestIDs...)
		c.answer(http.StatusOK, word, err)
	})
}

func (s *SharedWorkspaces) Show() http.HandlerFunc {
	return s.computer(func(c sharedCall, deviceID string) {
		var body struct {
			Document            json.RawMessage `json:"document"`
			Change              int64           `json:"change"`
			DeliveredRequestIDs []string        `json:"delivered_request_ids"`
		}
		if !c.decode(&body, maxSharedTurnBytes) {
			return
		}
		word, live, err := s.database.ShowSharedTurn(c.r.Context(), c.userID, c.spaceID, c.id, deviceID, chi.URLParam(c.r, "turnID"), body.Document, body.Change, body.DeliveredRequestIDs...)
		if err == nil && live != nil {
			s.realtime.tellLive(live)
		}
		c.answer(http.StatusOK, word, err)
	})
}

func (s *SharedWorkspaces) Finish() http.HandlerFunc {
	return s.computer(func(c sharedCall, deviceID string) {
		var body db.SharedFinish
		if !c.decode(&body, maxSharedTurnBytes) {
			return
		}
		c.answer(0, nil, s.database.FinishSharedTurn(c.r.Context(), c.userID, c.spaceID, c.id, deviceID, chi.URLParam(c.r, "turnID"), body))
	})
}

// tellLive tells a Space's people something that isn't kept, on this server and any other one beside it.
func (s *RealtimeService) tellLive(live *db.SharedLive) {
	if s == nil || len(live.UserIDs) == 0 {
		return
	}
	frame, err := json.Marshal(map[string]any{"type": "event", "event": live.Event})
	if err != nil {
		return
	}
	s.SendToUsers(live.UserIDs, frame)
	s.publishFanoutToUsers(realtimeFanoutLive, live.UserIDs, frame)
}
