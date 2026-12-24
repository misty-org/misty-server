package api

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type RunPassContext struct {
	OwnerUserID     string
	BotID           string
	JobID           string
	DeviceID        string
	Capabilities    []string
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
	return db.WithBotActor(ctx, db.BotActor{BotID: rp.BotID, RunID: rp.JobID})
}

func HasRunPassCapability(rp *RunPassContext, capability string) bool {
	if rp == nil {
		return true
	}
	return slices.Contains(rp.Capabilities, capability) || slices.Contains(rp.Capabilities, "*")
}

func RunPassAllowsSpace(rp *RunPassContext, spaceID string) bool {
	if rp == nil || spaceID == "" {
		return true
	}
	if len(rp.AllowedSpaceIDs) == 0 {
		return false
	}
	return slices.Contains(rp.AllowedSpaceIDs, spaceID)
}

func runPassBearerToken(r *http.Request) (string, bool) {
	token, ok := accounts.BearerTokenFromRequest(r)
	if !ok || !strings.HasPrefix(token, db.RunPassTokenPrefix) {
		return "", false
	}
	return token, true
}

func cleanRoutePathPreserveCase(rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(p)
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	lower := strings.ToLower(p)
	for _, prefix := range []string{"/api/v1", "/v1"} {
		if lower == prefix {
			return "/"
		}
		if strings.HasPrefix(lower, prefix+"/") {
			return p[len(prefix):]
		}
	}
	return p
}

func normalizeRoutePath(rawPath string) string {
	return strings.ToLower(cleanRoutePathPreserveCase(rawPath))
}

// IsForbiddenForRunPass hard-blocks privileged account, security, deletion, direct-posting,
// and memory-publishing routes whenever a Bot run pass is used.
func IsForbiddenForRunPass(method, rawPath string) bool {
	m := strings.ToUpper(strings.TrimSpace(method))
	p := normalizeRoutePath(rawPath)

	// Account, auth, password, 2FA, recovery, devices, sessions, operator, blocks, and remote computer control.
	for _, seg := range []string{
		"/operator/", "/auth/", "/login", "/register", "/logout",
		"/password", "/2fa", "/second-factor", "/totp", "/mfa", "/recovery",
		"/account", "/me/account", "/me/export", "/me/purge", "/me/delete", "/me/deletion",
		"/me/settings", "/me/profile", "/me/email", "/me/password",
		"/me/username", "/me/avatar", "/me/banner", "/me/status", "/me/blocked", "/me/invite-code", "/me/web-handoff",
		"/me/devices", "/me/device-confirmations", "/me/device-revocations", "/devices",
		"/me/sessions", "/sessions", "/me/computers", "/me/files/",
		"/me/bot-controls", "/me/bots/stop-all", "/stop-all-bots",
		"/run-passes", "/run-pass", "/card-versions", "/blocks",
		"/permanent", "/purge", "/add-to-library",
	} {
		if strings.Contains(p, seg) {
			return true
		}
	}

	// Redeeming Space invitations is strictly human-owner only.
	if (p == "/space-invitations" || strings.HasPrefix(p, "/space-invitations/")) && m != http.MethodGet {
		return true
	}

	// Mutating Bot cards or creating/deleting/administering Spaces is strictly human-owner only.
	if (p == "/me/bots" || strings.HasPrefix(p, "/me/bots/")) &&
		!strings.Contains(p, "/jobs") && !strings.Contains(p, "/usage") && !strings.Contains(p, "/audit") &&
		!strings.Contains(p, "/mentions") && !strings.Contains(p, "/automations") && !strings.Contains(p, "/exchanges") &&
		!strings.Contains(p, "/questions") &&
		m != http.MethodGet {
		return true
	}

	// Creating Spaces, mutating Space metadata, permanent deletes, and Space admin mutations.
	if p == "/spaces" && m != http.MethodGet {
		return true
	}
	if m == http.MethodDelete && strings.HasPrefix(p, "/spaces/") {
		return true
	}
	if strings.HasPrefix(p, "/spaces/") && m != http.MethodGet {
		// PATCH/PUT/POST directly on /spaces/{id}
		if strings.Count(p, "/") == 2 {
			return true
		}
		for _, adminSeg := range []string{
			"/security", "/transfer", "/leave", "/members", "/roles", "/invitations",
			"/join-requests", "/avatar", "/reports", "/reactions", "/conversations",
			"/messages", "/task-comments",
		} {
			if strings.Contains(p, adminSeg) {
				return true
			}
		}
		if strings.Contains(p, "/tasks/") && strings.HasSuffix(p, "/comments") {
			return true
		}
	}

	// Direct message / Space chat / conversation posting and mention publishing require owner approval.
	if strings.Contains(p, "/dm") && m != http.MethodGet {
		return true
	}
	if strings.Contains(p, "/reactions") && m != http.MethodGet {
		return true
	}
	if strings.HasSuffix(p, "/publish") {
		return true
	}

	// Memory publishing / visibility sharing is strictly human-owner only.
	if strings.Contains(p, "/memory") &&
		(strings.Contains(p, "/public") || strings.Contains(p, "/share") || strings.Contains(p, "/publish")) {
		return true
	}

	// Approval answers, calendar suggestion resolution, and automation script approvals are human-only.
	if strings.HasSuffix(p, "/answer") || strings.HasSuffix(p, "/approve") ||
		strings.HasSuffix(p, "/approve-script") || strings.HasSuffix(p, "/confirm") || strings.HasSuffix(p, "/refuse") ||
		strings.HasSuffix(p, "/accept") || strings.HasSuffix(p, "/decline") || strings.HasSuffix(p, "/undo") {
		return true
	}

	return false
}

func extractSpaceIDFromPath(rawPath string) string {
	p := cleanRoutePathPreserveCase(rawPath)
	if !strings.HasPrefix(strings.ToLower(p), "/spaces/") {
		return ""
	}
	rest := p[len("/spaces/"):]
	spaceID, _, _ := strings.Cut(rest, "/")
	return spaceID
}

// RunPassMiddleware authenticates `Authorization: Bearer mrp_<token>` requests against owner_bot_run_passes
// and hard-blocks forbidden routes before any downstream handler executes.
func RunPassMiddleware(database *db.Database) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := runPassBearerToken(r)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			pass, err := database.VerifyRunPass(r.Context(), token)
			if err != nil {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_run_pass"})
				return
			}
			if IsForbiddenForRunPass(r.Method, r.URL.Path) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
				return
			}
			rp := &RunPassContext{
				OwnerUserID:     pass.OwnerUserID,
				BotID:           pass.BotID,
				JobID:           pass.JobID,
				DeviceID:        pass.DeviceID,
				Capabilities:    pass.Capabilities,
				AllowedSpaceIDs: pass.AllowedSpaceIDs,
			}
			if spaceID := extractSpaceIDFromPath(r.URL.Path); spaceID != "" && !RunPassAllowsSpace(rp, spaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_space_forbidden"})
				return
			}
			next.ServeHTTP(w, r.WithContext(WithRunPassContext(r.Context(), rp)))
		})
	}
}

func authenticatedUserOrRunPass(w http.ResponseWriter, r *http.Request, database *db.Database) (string, *RunPassContext, bool) {
	if rp, ok := RunPassFromContext(r.Context()); ok {
		return rp.OwnerUserID, rp, true
	}
	if token, ok := runPassBearerToken(r); ok {
		pass, err := database.VerifyRunPass(r.Context(), token)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_run_pass"})
			return "", nil, false
		}
		if IsForbiddenForRunPass(r.Method, r.URL.Path) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return "", nil, false
		}
		rp := &RunPassContext{
			OwnerUserID:     pass.OwnerUserID,
			BotID:           pass.BotID,
			JobID:           pass.JobID,
			DeviceID:        pass.DeviceID,
			Capabilities:    pass.Capabilities,
			AllowedSpaceIDs: pass.AllowedSpaceIDs,
		}
		if spaceID := extractSpaceIDFromPath(r.URL.Path); spaceID != "" && !RunPassAllowsSpace(rp, spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_space_forbidden"})
			return "", nil, false
		}
		return rp.OwnerUserID, rp, true
	}
	userID, ok := authenticatedUser(w, r, database)
	return userID, nil, ok
}

func requireHumanOwner(w http.ResponseWriter, r *http.Request, database *db.Database) (string, bool) {
	if _, isRunPass := RunPassFromContext(r.Context()); isRunPass {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
		return "", false
	}
	if _, hasRunPassToken := runPassBearerToken(r); hasRunPassToken {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
		return "", false
	}
	return authenticatedUser(w, r, database)
}

func writeBotError(w http.ResponseWriter, err error, current any) {
	switch {
	case errors.Is(err, db.ErrSpaceRequired):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "space_required"})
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
	case errors.Is(err, db.ErrAutomationLimit):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "automation_limit"})
	case errors.Is(err, db.ErrAutomationAlreadyClaimed):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "already_claimed"})
	case errors.Is(err, db.ErrAutomationWrongDevice):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "wrong_device"})
	case errors.Is(err, db.ErrAutomationDisabled):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "automation_disabled"})
	case errors.Is(err, db.ErrAutomationScriptUnapprove):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "script_approval_required"})
	case errors.Is(err, db.ErrBotToBotDisabled):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_to_bot_disabled"})
	case errors.Is(err, db.ErrBotDelegationDepth):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "delegation_depth_exceeded"})
	case errors.Is(err, db.ErrSameBotExchange):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "same_bot_exchange"})
	case errors.Is(err, db.ErrBotBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "bot_busy"})
	default:
		writeOwnerSyncError(w, err, current)
	}
}
