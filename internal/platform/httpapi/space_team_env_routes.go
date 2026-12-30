package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	maxTeamPolicyBodyBytes     = 128 << 10
	maxTeamSkillBodyBytes      = 768 << 10
	maxTeamMcpBodyBytes        = 64 << 10
	maxTeamModelGuideBodyBytes = 64 << 10
)

func GetSpaceTeamEnvironment(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		env, err := database.GetSpaceTeamEnvironment(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerTeamEnv(w, env, nil, err)
	}
}

// ── TEAM-09: Space Approval Policy & Permission Document History ────────────

func GetSpaceTeamApprovalPolicy(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		policy, err := database.GetSpaceTeamApprovalPolicy(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerTeamEnv(w, policy, nil, err)
	}
}

func SaveSpaceTeamApprovalPolicy(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Revision    int64              `json:"revision"`
			PlainPolicy db.TeamPlainPolicy `json:"plain_policy"`
			Summary     string             `json:"summary"`
		}
		if decodeJSONUpTo(w, r, &body, maxTeamPolicyBodyBytes) != nil {
			return
		}
		policy, err := database.SaveSpaceTeamApprovalPolicy(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			body.Revision,
			body.PlainPolicy,
			body.Summary,
		)
		answerTeamEnv(w, policy, policy, err)
	}
}

func ListSpacePermissionHistory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		limit := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil {
				limit = parsed
			}
		}
		entries, canEdit, err := database.ListSpacePermissionHistory(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			r.URL.Query().Get("page"),
			limit,
		)
		answerTeamEnv(w, map[string]any{
			"entries":  entries,
			"can_edit": canEdit,
		}, nil, err)
	}
}

func RestoreSpacePermissionHistory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Summary string `json:"summary"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				rejectInvalidJSON(w)
				return
			}
			if err := decoder.Decode(&struct{}{}); err != nil && !errors.Is(err, io.EOF) {
				rejectInvalidJSON(w)
				return
			}
		}
		result, err := database.RestoreSpacePermissionHistory(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "historyID"),
			body.Summary,
		)
		answerTeamEnv(w, result, nil, err)
	}
}

// ── TEAM-10: Space Team Skills ──────────────────────────────────────────────

func ListSpaceTeamSkills(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		skills, canEdit, err := database.ListSpaceTeamSkills(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerTeamEnv(w, map[string]any{
			"skills":   skills,
			"can_edit": canEdit,
		}, nil, err)
	}
}

func CreateSpaceTeamSkill(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body db.SpaceTeamSkillInput
		if decodeJSONUpTo(w, r, &body, maxTeamSkillBodyBytes) != nil {
			return
		}
		skill, err := database.CreateSpaceTeamSkill(r.Context(), userID, chi.URLParam(r, "spaceID"), body)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusCreated, skill)
			return
		}
		answerTeamEnv(w, nil, nil, err)
	}
}

func UpdateSpaceTeamSkill(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body db.SpaceTeamSkillInput
		if decodeJSONUpTo(w, r, &body, maxTeamSkillBodyBytes) != nil {
			return
		}
		skill, err := database.UpdateSpaceTeamSkill(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "skillID"),
			body,
		)
		answerTeamEnv(w, skill, nil, err)
	}
}

func DeleteSpaceTeamSkill(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		err := database.DeleteSpaceTeamSkill(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "skillID"),
		)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		answerTeamEnv(w, nil, nil, err)
	}
}

// ── TEAM-10: Space Team MCP Servers ─────────────────────────────────────────

func ListSpaceTeamMcpServers(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		servers, canEdit, err := database.ListSpaceTeamMcpServers(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerTeamEnv(w, map[string]any{
			"mcp_servers": servers,
			"can_edit":    canEdit,
		}, nil, err)
	}
}

func CreateSpaceTeamMcpServer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body db.SpaceTeamMcpServerInput
		if decodeJSONUpTo(w, r, &body, maxTeamMcpBodyBytes) != nil {
			return
		}
		server, err := database.CreateSpaceTeamMcpServer(r.Context(), userID, chi.URLParam(r, "spaceID"), body)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusCreated, server)
			return
		}
		answerTeamEnv(w, nil, nil, err)
	}
}

func UpdateSpaceTeamMcpServer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body db.SpaceTeamMcpServerInput
		if decodeJSONUpTo(w, r, &body, maxTeamMcpBodyBytes) != nil {
			return
		}
		server, err := database.UpdateSpaceTeamMcpServer(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "serverID"),
			body,
		)
		answerTeamEnv(w, server, nil, err)
	}
}

func DeleteSpaceTeamMcpServer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		err := database.DeleteSpaceTeamMcpServer(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "serverID"),
		)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		answerTeamEnv(w, nil, nil, err)
	}
}

// ── TEAM-11: Space Team Model Selection Guide ───────────────────────────────

func GetSpaceTeamModelGuide(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		guide, err := database.GetSpaceTeamModelGuide(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerTeamEnv(w, guide, nil, err)
	}
}

func SaveSpaceTeamModelGuide(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Revision int64  `json:"revision"`
			Content  string `json:"content"`
		}
		if decodeJSONUpTo(w, r, &body, maxTeamModelGuideBodyBytes) != nil {
			return
		}
		guide, err := database.SaveSpaceTeamModelGuide(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			body.Revision,
			body.Content,
		)
		answerTeamEnv(w, guide, guide, err)
	}
}

func answerTeamEnv(w http.ResponseWriter, body any, current any, err error) {
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, body)
	case errors.Is(err, db.ErrTeamEnvSecretRejected):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code":    "secret_rejected",
			"message": "Credentials, API keys, and tokens cannot be synced in Space team settings. Store secrets locally on each computer.",
		})
	case errors.Is(err, db.ErrTeamEnvDuplicate):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":    "already_exists",
			"message": "A team item with that name or slug already exists in this Space.",
		})
	case errors.Is(err, db.ErrTeamEnvLimit):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":    "team_env_limit_reached",
			"message": "This Space has reached the maximum number of team items.",
		})
	case errors.Is(err, db.ErrOwnerSyncConflict):
		writeOwnerSyncError(w, err, current)
	case errors.Is(err, db.ErrSpaceForbidden), errors.Is(err, db.ErrSpaceNotFound), errors.Is(err, db.ErrSpaceInvalid):
		writeSpaceError(w, err)
	default:
		writeBotError(w, err, current)
	}
}
