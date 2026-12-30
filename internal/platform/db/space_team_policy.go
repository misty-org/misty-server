package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func defaultTeamPlainPolicy() TeamPlainPolicy {
	return TeamPlainPolicy{
		Environment: "",
		AskFirst:    []string{},
		NeverAllow:  []string{},
		Notes:       "",
	}
}

func normalizePlainPolicy(in TeamPlainPolicy) (TeamPlainPolicy, error) {
	out := TeamPlainPolicy{
		Environment: strings.TrimSpace(in.Environment),
		AskFirst:    []string{},
		NeverAllow:  []string{},
		Notes:       strings.TrimSpace(in.Notes),
	}
	if utf8.RuneCountInString(out.Environment) > maxTeamPolicyTextRunes || hasDisallowedControlChars(out.Environment, true) {
		return TeamPlainPolicy{}, ErrSpaceInvalid
	}
	if utf8.RuneCountInString(out.Notes) > maxTeamPolicyTextRunes || hasDisallowedControlChars(out.Notes, true) {
		return TeamPlainPolicy{}, ErrSpaceInvalid
	}
	if containsSecretMaterial(out.Environment) || containsSecretMaterial(out.Notes) {
		return TeamPlainPolicy{}, ErrTeamEnvSecretRejected
	}
	cleanList := func(items []string) ([]string, error) {
		if len(items) > maxTeamPolicyRules {
			return nil, ErrSpaceInvalid
		}
		res := make([]string, 0, len(items))
		seen := make(map[string]struct{}, len(items))
		for _, item := range items {
			line := strings.TrimSpace(item)
			if line == "" {
				continue
			}
			if utf8.RuneCountInString(line) > maxTeamPolicyRuleRunes || hasDisallowedControlChars(line, false) {
				return nil, ErrSpaceInvalid
			}
			if containsSecretMaterial(line) {
				return nil, ErrTeamEnvSecretRejected
			}
			key := strings.ToLower(line)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			res = append(res, line)
		}
		return res, nil
	}
	var err error
	if out.AskFirst, err = cleanList(in.AskFirst); err != nil {
		return TeamPlainPolicy{}, err
	}
	if out.NeverAllow, err = cleanList(in.NeverAllow); err != nil {
		return TeamPlainPolicy{}, err
	}
	return out, nil
}

func cleanSummary(summary, fallback string) (string, error) {
	s := strings.TrimSpace(summary)
	if s == "" {
		s = fallback
	}
	if utf8.RuneCountInString(s) > maxTeamSummaryRunes || hasDisallowedControlChars(s, false) {
		return "", ErrSpaceInvalid
	}
	if containsSecretMaterial(s) {
		return "", ErrTeamEnvSecretRejected
	}
	return s, nil
}

func summarizeRulesChange(before, after agentrules.Rules) string {
	parts := []string{}
	if before.Read != after.Read {
		parts = append(parts, fmt.Sprintf("read %s -> %s", before.Read, after.Read))
	}
	if before.ShareOutside != after.ShareOutside {
		parts = append(parts, fmt.Sprintf("share outside %s -> %s", before.ShareOutside, after.ShareOutside))
	}
	if before.ChangesPerHour != after.ChangesPerHour {
		parts = append(parts, fmt.Sprintf("hourly limit %d -> %d", before.ChangesPerHour, after.ChangesPerHour))
	}
	groups := make([]string, 0, len(after.Change))
	for k := range after.Change {
		groups = append(groups, k)
	}
	slices.Sort(groups)
	for _, group := range groups {
		if before.Change[group] != after.Change[group] {
			parts = append(parts, fmt.Sprintf("%s %s -> %s", group, before.Change[group], after.Change[group]))
		}
	}
	if strings.TrimSpace(before.Notes) != strings.TrimSpace(after.Notes) {
		parts = append(parts, "updated notes")
	}
	if len(before.Places) != len(after.Places) {
		parts = append(parts, "updated place overrides")
	} else {
		for k, v := range after.Places {
			if before.Places[k] != v {
				parts = append(parts, "updated place overrides")
				break
			}
		}
	}
	if len(parts) == 0 {
		return "Saved page rules"
	}
	joined := "Updated " + strings.Join(parts, ", ")
	if utf8.RuneCountInString(joined) > maxTeamSummaryRunes {
		runes := []rune(joined)
		joined = string(runes[:maxTeamSummaryRunes-3]) + "..."
	}
	return joined
}

// recordPermissionDocumentHistoryTx appends a revision snapshot into space_permission_document_history.
func recordPermissionDocumentHistoryTx(
	ctx context.Context,
	tx *sql.Tx,
	spaceID, page string,
	revision int64,
	rules json.RawMessage,
	plainPolicy *TeamPlainPolicy,
	summary, updatedBy string,
) (SpacePermissionHistoryEntry, error) {
	if len(rules) == 0 {
		rules = json.RawMessage(`{}`)
	}
	canonicalRules, err := security.CanonicalJSON(rules)
	if err != nil {
		return SpacePermissionHistoryEntry{}, err
	}
	var plainArg any
	if plainPolicy != nil {
		encoded, err := json.Marshal(plainPolicy)
		if err != nil {
			return SpacePermissionHistoryEntry{}, err
		}
		canonicalPlain, err := security.CanonicalJSON(encoded)
		if err != nil {
			return SpacePermissionHistoryEntry{}, err
		}
		plainArg = string(canonicalPlain)
	}
	var updatedByArg any
	if strings.TrimSpace(updatedBy) != "" {
		updatedByArg = updatedBy
	}
	id := "pdhist_" + uuid.NewString()
	var createdAt time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO space_permission_document_history(
			id, space_id, page, revision, rules, plain_policy, summary, updated_by
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT(space_id, page, revision) DO UPDATE SET
			rules = space_permission_document_history.rules
		RETURNING id, created_at`,
		id, spaceID, page, revision, string(canonicalRules), plainArg, summary, updatedByArg,
	).Scan(&id, &createdAt)
	if err != nil {
		return SpacePermissionHistoryEntry{}, err
	}
	var updatedByName string
	if updatedBy != "" {
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, updatedBy).Scan(&updatedByName)
	}
	return SpacePermissionHistoryEntry{
		ID:            id,
		SpaceID:       spaceID,
		Page:          page,
		Revision:      revision,
		Rules:         canonicalRules,
		PlainPolicy:   plainPolicy,
		Summary:       summary,
		UpdatedBy:     updatedBy,
		UpdatedByName: updatedByName,
		CreatedAt:     createdAt,
	}, nil
}

func backfillPermissionDocumentHistoryTx(
	ctx context.Context,
	tx *sql.Tx,
	spaceID, page string,
	before savedRules,
) error {
	if before.revision <= 0 || len(before.raw) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_permission_document_history(
			id, space_id, page, revision, rules, plain_policy, summary, updated_by, created_at
		) VALUES($1,$2,$3,$4,$5,NULL,$6,NULL,COALESCE($7, now()))
		ON CONFLICT(space_id, page, revision) DO NOTHING`,
		"pdhist_"+uuid.NewString(), spaceID, page, before.revision, string(before.raw), "Previous saved revision", before.updatedAt,
	)
	return err
}

func approvalPolicyTx(ctx context.Context, tx *sql.Tx, spaceID string, canEdit bool) (SpaceTeamApprovalPolicy, error) {
	out := SpaceTeamApprovalPolicy{
		SpaceID:     spaceID,
		Revision:    0,
		CanEdit:     canEdit,
		PlainPolicy: defaultTeamPlainPolicy(),
	}
	var raw []byte
	var updatedBy sql.NullString
	var updatedByName string
	var updatedAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT p.revision, p.plain_policy, p.summary, p.updated_by, COALESCE(u.username,''), p.updated_at
		FROM space_team_approval_policies p LEFT JOIN users u ON u.id=p.updated_by
		WHERE p.space_id=$1`, spaceID).Scan(&out.Revision, &raw, &out.Summary, &updatedBy, &updatedByName, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return SpaceTeamApprovalPolicy{}, err
	}
	if err := json.Unmarshal(raw, &out.PlainPolicy); err != nil {
		return SpaceTeamApprovalPolicy{}, err
	}
	if out.PlainPolicy.AskFirst == nil {
		out.PlainPolicy.AskFirst = []string{}
	}
	if out.PlainPolicy.NeverAllow == nil {
		out.PlainPolicy.NeverAllow = []string{}
	}
	out.UpdatedBy = updatedBy.String
	out.UpdatedByName = updatedByName
	out.UpdatedAt = &updatedAt
	return out, nil
}

func (db *Database) GetSpaceTeamApprovalPolicy(ctx context.Context, userID, spaceID string) (*SpaceTeamApprovalPolicy, error) {
	var out SpaceTeamApprovalPolicy
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		out, err = approvalPolicyTx(ctx, tx, spaceID, canManageTeamEnv(access))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) SaveSpaceTeamApprovalPolicy(
	ctx context.Context,
	userID, spaceID string,
	expectedRevision int64,
	policy TeamPlainPolicy,
	summary string,
) (*SpaceTeamApprovalPolicy, error) {
	if expectedRevision < 0 {
		return nil, ErrSpaceInvalid
	}
	normalized, err := normalizePlainPolicy(policy)
	if err != nil {
		return nil, err
	}
	cleanSum, err := cleanSummary(summary, "Updated Space approval policy")
	if err != nil {
		return nil, err
	}
	rawPolicy, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	canonicalPolicy, err := security.CanonicalJSON(rawPolicy)
	if err != nil {
		return nil, err
	}
	var current SpaceTeamApprovalPolicy
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		query := `UPDATE space_team_approval_policies
			SET revision=revision+1, plain_policy=$3, summary=$4, updated_by=$5, updated_at=now()
			WHERE space_id=$1 AND revision=$2`
		if expectedRevision == 0 {
			query = `INSERT INTO space_team_approval_policies(space_id, revision, plain_policy, summary, updated_by)
				VALUES($1, $2::bigint+1, $3, $4, $5) ON CONFLICT DO NOTHING`
		}
		res, err := tx.ExecContext(ctx, query, spaceID, expectedRevision, string(canonicalPolicy), cleanSum, userID)
		if err != nil {
			return err
		}
		if current, err = approvalPolicyTx(ctx, tx, spaceID, true); err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrOwnerSyncConflict
		}
		if _, err := recordPermissionDocumentHistoryTx(ctx, tx, spaceID, TeamPlainPolicyPage, current.Revision, json.RawMessage(`{}`), &normalized, cleanSum, userID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, TeamPlainPolicyPage, map[string]any{
			"kind":     "approval_policy",
			"revision": current.Revision,
		})
		return err
	})
	if err != nil {
		if errors.Is(err, ErrOwnerSyncConflict) {
			return &current, err
		}
		return nil, err
	}
	return &current, nil
}
