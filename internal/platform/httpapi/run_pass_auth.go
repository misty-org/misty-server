package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// RunApprovalHeader carries the question a run's owner said yes to.
const RunApprovalHeader = "Misty-Approval"

// RunSpaceNameHeader carries the name of the Space a run's request was about, for what its owner is told later.
const RunSpaceNameHeader = "Misty-Space-Name"

// RunReadsHeader carries what a run read on its own computer and on the web since it last said so.
const RunReadsHeader = "Misty-Run-Reads"

// RunPassContext is the run behind a request. BotID and JobID are empty for an ordinary agent.
type RunPassContext struct {
	Run         *db.OwnerRun
	OwnerUserID string
	BotID       string
	JobID       string
	DeviceID    string
	SessionID   string
	// AllowedSpaceIDs is nil for every Space the owner is in.
	AllowedSpaceIDs []string
}

type runPassCtxKey struct{}

func RunPassFromContext(ctx context.Context) (*RunPassContext, bool) {
	if ctx == nil {
		return nil, false
	}
	rp, ok := ctx.Value(runPassCtxKey{}).(*RunPassContext)
	return rp, ok && rp != nil
}

func WithRunPassContext(ctx context.Context, rp *RunPassContext) context.Context {
	if rp == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, runPassCtxKey{}, rp)
	runID := rp.JobID
	if runID == "" && rp.Run != nil {
		runID = rp.Run.ID
	}
	return db.WithBotActor(ctx, db.BotActor{BotID: rp.BotID, RunID: runID})
}

func runPassContextOf(run *db.OwnerRun) *RunPassContext {
	return &RunPassContext{Run: run, OwnerUserID: run.OwnerUserID, BotID: run.BotID, JobID: run.JobID, DeviceID: run.DeviceID,
		SessionID: run.SessionID, AllowedSpaceIDs: run.SpaceIDs}
}

func RunPassAllowsSpace(rp *RunPassContext, spaceID string) bool {
	return rp == nil || spaceID == "" || rp.AllowedSpaceIDs == nil || slices.Contains(rp.AllowedSpaceIDs, spaceID)
}

// allowsBot holds for a Bot's run about that Bot itself. People, and the agents they work with, may look at them all.
func (rp *RunPassContext) allowsBot(botID string) bool {
	return rp == nil || rp.BotID == "" || rp.BotID == botID
}

// botOr is the Bot a request is about. A Bot's run only ever speaks for itself.
func (rp *RunPassContext) botOr(asked string) string {
	if rp != nil && rp.BotID != "" {
		return rp.BotID
	}
	return asked
}

func runPassBearerToken(r *http.Request) (string, bool) {
	token, ok := accounts.BearerTokenFromRequest(r)
	return token, ok && strings.HasPrefix(token, db.RunPassTokenPrefix)
}

// RunPassMiddleware is the only way in for a run's pass. It finds the request in the one table of what passes open,
// decides it by the permits, and keeps what it read. Everything else is refused before any handler runs.
func RunPassMiddleware(database *db.Database) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := runPassBearerToken(r)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			run, err := database.VerifyRunPass(r.Context(), token)
			if errors.Is(err, db.ErrRunPassInvalid) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_run_pass"})
				return
			}
			if err != nil {
				writeBotError(w, err, nil)
				return
			}
			serveRun(w, r, database, runPassContextOf(run), next)
		})
	}
}

func serveRun(w http.ResponseWriter, r *http.Request, database *db.Database, rp *RunPassContext, next http.Handler) {
	route, found, known := findRunRoute(r)
	if !known {
		refuseRunPass(w)
		return
	}
	ctx := WithRunPassContext(r.Context(), rp)
	if said := r.Header.Get(RunReadsHeader); said != "" {
		var reads db.RunReads
		plain, err := url.QueryUnescape(said)
		if err != nil || json.Unmarshal([]byte(plain), &reads) != nil {
			_ = rejectInvalidJSON(w)
			return
		}
		if err := database.NoteRunReads(r.Context(), rp.Run, reads); err != nil {
			writeRunDecisionError(w, err)
			return
		}
	}
	if route.tool == "" {
		botID, jobID := found.URLParam("botID"), found.URLParam("jobID")
		if route.job && (rp.BotID == "" || (botID != "" && botID != rp.BotID) || (jobID != "" && jobID != rp.JobID)) {
			refuseRunPass(w)
			return
		}
		if keyed, ok := claimRunRequest(w, r, database, rp.Run, route.name); ok {
			keyed.serve(w, r.WithContext(db.WithRunAccess(ctx, db.NewRunAccess(rp.Run))), next, func(context.Context) error { return nil })
		}
		return
	}
	request, err := runRequestOf(w, r, route, found)
	if errors.Is(err, errRunFieldRefused) {
		refuseRunPass(w)
		return
	}
	if err != nil {
		_ = rejectInvalidJSON(w)
		return
	}
	// The path of a scheduled message names neither its Space nor its channel, and both have a say.
	if id := found.URLParam("scheduledID"); id != "" {
		spaceID, conversationID, err := database.ScheduledMessagePlace(r.Context(), rp.Run.OwnerUserID, id)
		if err != nil {
			writeRunDecisionError(w, err)
			return
		}
		request.SpaceID = spaceID
		if conversationID != "" {
			request.Places["channel"] = append(request.Places["channel"], conversationID)
		}
	}
	// What was answered before is about a Space too, and another run of the family may not work in it.
	if !RunPassAllowsSpace(rp, request.SpaceID) {
		writeRunDecisionError(w, db.ErrSpaceForbidden)
		return
	}
	keyed, ok := claimRunRequest(w, r, database, rp.Run, route.name)
	if !ok {
		return
	}
	decision, err := database.AllowRun(r.Context(), rp.Run, request)
	if err != nil || decision.Decision != agentrules.DecidedYes {
		keyed.release(r.Context())
		if err != nil {
			writeRunDecisionError(w, err)
		} else {
			writeRunRefusal(w, decision)
		}
		return
	}
	if decision.SpaceName != "" {
		w.Header().Set(RunSpaceNameHeader, url.QueryEscape(decision.SpaceName))
	}
	keyed.serve(w, r.WithContext(decision.Context(ctx)), next, func(ctx context.Context) error { return database.ForgiveRun(ctx, decision) })
}

func refuseRunPass(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
}

func writeRunDecisionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSpaceForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_space_forbidden"})
	case errors.Is(err, db.ErrSpaceNotFound):
		writeSpaceError(w, err)
	default:
		writeBotError(w, err, nil)
	}
}

func writeRunRefusal(w http.ResponseWriter, decision *db.RunDecision) {
	answer := map[string]any{"page": decision.Page, "space_id": decision.SpaceID, "space_name": decision.SpaceName,
		"reason": decision.Reason}
	status := http.StatusForbidden
	switch decision.Decision {
	case agentrules.DecidedLimit:
		answer["code"], status = "limit_reached", http.StatusTooManyRequests
	case agentrules.DecidedAsk:
		answer["code"], answer["rule"], answer["action"], answer["from"] = "approval_required", decision.Rule, decision.Tool, decision.From
		if decision.Place != "" {
			answer["place"] = decision.Place
		}
	default:
		answer["code"], answer["rule"] = "document_refused", decision.Rule
	}
	writeJSON(w, status, answer)
}

func authenticatedUserOrRunPass(w http.ResponseWriter, r *http.Request, database *db.Database) (string, *RunPassContext, bool) {
	rp, _ := RunPassFromContext(r.Context())
	userID, ok := authenticatedUser(w, r, database)
	return userID, rp, ok
}

func requireHumanOwner(w http.ResponseWriter, r *http.Request, database *db.Database) (string, bool) {
	if _, isRun := RunPassFromContext(r.Context()); isRun {
		refuseRunPass(w)
		return "", false
	}
	return authenticatedUser(w, r, database)
}

func writeBotError(w http.ResponseWriter, err error, current any) {
	switch {
	case errors.Is(err, db.ErrSpaceRequired):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "space_required"})
	case errors.Is(err, db.ErrLeadExists):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "lead_exists"})
	case errors.Is(err, db.ErrCardSignatureRequired):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "card_signature_required"})
	case errors.Is(err, db.ErrInvalidCardSignature):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "invalid_card_signature"})
	case errors.Is(err, db.ErrDeviceNotConfirmed):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_not_confirmed"})
	case errors.Is(err, db.ErrBotRequiresReconfirm):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_requires_reconfirm"})
	case errors.Is(err, db.ErrBotDisabled):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_disabled"})
	case errors.Is(err, db.ErrDailyLimitExceeded):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "daily_limit_exceeded"})
	case errors.Is(err, db.ErrBotJobNotActive):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "job_not_active"})
	case errors.Is(err, db.ErrRunPassInvalid):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_run_pass"})
	case errors.Is(err, db.ErrQuestionAlreadyAnswered):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "question_already_answered"})
	case errors.Is(err, db.ErrQuestionExpired):
		writeJSON(w, http.StatusGone, map[string]string{"code": "question_expired"})
	case errors.Is(err, db.ErrInvalidAnswerSignature):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "invalid_answer_signature"})
	case errors.Is(err, db.ErrBotToBotDisabled):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_to_bot_disabled"})
	case errors.Is(err, db.ErrBotDelegationDepth):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "delegation_depth_exceeded"})
	case errors.Is(err, db.ErrSameBotExchange):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "same_bot_exchange"})
	case errors.Is(err, db.ErrInvalidSignature):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "invalid_signature"})
	case errors.Is(err, db.ErrRunTooDeep):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "too_deep"})
	case errors.Is(err, db.ErrRunStopped):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "run_stopped"})
	case errors.Is(err, db.ErrRunLimit):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "limit_reached"})
	case errors.Is(err, db.ErrBotBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "bot_busy"})
	case errors.Is(err, db.ErrExchangeNotOpen):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "exchange_not_open"})
	case errors.Is(err, db.ErrWrongComputer):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "wrong_device"})
	case errors.Is(err, db.ErrNotYoursToRestore):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "not_yours_to_restore"})
	default:
		writeOwnerSyncError(w, err, current)
	}
}
