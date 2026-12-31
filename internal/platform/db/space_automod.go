package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

var ErrAutoModBlocked = errors.New("blocked by Space moderation rule")

type SpaceAutoModRule struct {
	ID                        string    `json:"id"`
	SpaceID                   string    `json:"space_id"`
	Name                      string    `json:"name"`
	Enabled                   bool      `json:"enabled"`
	TriggerKind               string    `json:"trigger_kind"`
	Keywords                  []string  `json:"keywords"`
	MentionLimit              int       `json:"mention_limit"`
	SpamCount                 int       `json:"spam_count"`
	SpamWindowSeconds         int       `json:"spam_window_seconds"`
	CheckProfiles             bool      `json:"check_profiles"`
	ActionBlock               bool      `json:"action_block"`
	ActionAlertConversationID string    `json:"action_alert_conversation_id,omitempty"`
	ActionTimeoutSeconds      int       `json:"action_timeout_seconds"`
	CreatedAt                 time.Time `json:"created_at"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

type SpaceAutoModRuleInput struct {
	Name                      string   `json:"name"`
	Enabled                   *bool    `json:"enabled"`
	TriggerKind               string   `json:"trigger_kind"`
	Keywords                  []string `json:"keywords"`
	MentionLimit              int      `json:"mention_limit"`
	SpamCount                 int      `json:"spam_count"`
	SpamWindowSeconds         int      `json:"spam_window_seconds"`
	CheckProfiles             bool     `json:"check_profiles"`
	ActionBlock               bool     `json:"action_block"`
	ActionAlertConversationID string   `json:"action_alert_conversation_id"`
	ActionTimeoutSeconds      int      `json:"action_timeout_seconds"`
}

func requireAutoModManagerTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return err
	}
	if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionMessagesManage) {
		return ErrSpaceForbidden
	}
	return nil
}

func normalizeAutoModInput(in SpaceAutoModRuleInput) (SpaceAutoModRuleInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	if len([]rune(in.Name)) < 1 || len([]rune(in.Name)) > 80 {
		return in, ErrSpaceInvalid
	}
	switch in.TriggerKind {
	case "blocked_words", "mention_limit", "spam_burst":
	default:
		return in, ErrSpaceInvalid
	}
	cleanKeywords := []string{}
	seen := map[string]bool{}
	for _, kw := range in.Keywords {
		kw = strings.TrimSpace(kw)
		if kw == "" || len([]rune(kw)) > 80 {
			continue
		}
		low := strings.ToLower(kw)
		if !seen[low] {
			seen[low] = true
			cleanKeywords = append(cleanKeywords, kw)
		}
		if len(cleanKeywords) >= 200 {
			break
		}
	}
	in.Keywords = cleanKeywords
	if in.TriggerKind == "blocked_words" && len(in.Keywords) == 0 {
		return in, ErrSpaceInvalid
	}
	if in.MentionLimit == 0 {
		in.MentionLimit = 5
	}
	if in.MentionLimit < 1 || in.MentionLimit > 50 {
		return in, ErrSpaceInvalid
	}
	if in.SpamCount == 0 {
		in.SpamCount = 5
	}
	if in.SpamCount < 2 || in.SpamCount > 30 {
		return in, ErrSpaceInvalid
	}
	if in.SpamWindowSeconds == 0 {
		in.SpamWindowSeconds = 10
	}
	if in.SpamWindowSeconds < 3 || in.SpamWindowSeconds > 120 {
		return in, ErrSpaceInvalid
	}
	if in.ActionTimeoutSeconds < 0 || in.ActionTimeoutSeconds > 604800 {
		return in, ErrSpaceInvalid
	}
	in.ActionAlertConversationID = strings.TrimSpace(in.ActionAlertConversationID)
	if !in.ActionBlock && in.ActionAlertConversationID == "" && in.ActionTimeoutSeconds == 0 {
		return in, ErrSpaceInvalid
	}
	return in, nil
}

func validateAlertChannelTx(ctx context.Context, tx *sql.Tx, spaceID, convID string) error {
	if convID == "" {
		return nil
	}
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM space_conversations WHERE id=$1 AND space_id=$2 AND audience='space' AND kind='text'
	)`, convID, spaceID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrSpaceInvalid
	}
	return nil
}

func scanAutoModRule(scan func(...any) error) (SpaceAutoModRule, error) {
	var r SpaceAutoModRule
	var keywords pq.StringArray
	var alertID sql.NullString
	err := scan(
		&r.ID, &r.SpaceID, &r.Name, &r.Enabled, &r.TriggerKind, &keywords,
		&r.MentionLimit, &r.SpamCount, &r.SpamWindowSeconds, &r.CheckProfiles,
		&r.ActionBlock, &alertID, &r.ActionTimeoutSeconds, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return r, err
	}
	r.Keywords = []string(keywords)
	if r.Keywords == nil {
		r.Keywords = []string{}
	}
	r.ActionAlertConversationID = alertID.String
	return r, nil
}

func (db *Database) SpaceAutoModRules(ctx context.Context, actorID, spaceID string) ([]SpaceAutoModRule, error) {
	out := []SpaceAutoModRule{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAutoModManagerTx(ctx, tx, spaceID, actorID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,name,enabled,trigger_kind,keywords,
			mention_limit,spam_count,spam_window_seconds,check_profiles,
			action_block,action_alert_conversation_id,action_timeout_seconds,created_at,updated_at
			FROM space_automod_rules WHERE space_id=$1 ORDER BY created_at ASC`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanAutoModRule(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) CreateSpaceAutoModRule(ctx context.Context, actorID, spaceID string, raw SpaceAutoModRuleInput) (*SpaceAutoModRule, error) {
	in, err := normalizeAutoModInput(raw)
	if err != nil {
		return nil, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var created SpaceAutoModRule
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAutoModManagerTx(ctx, tx, spaceID, actorID); err != nil {
			return err
		}
		if err := validateAlertChannelTx(ctx, tx, spaceID, in.ActionAlertConversationID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_automod_rules WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
			return err
		}
		if count >= 25 {
			return ErrSpaceLimit
		}
		id := "am_" + uuid.NewString()
		row := tx.QueryRowContext(ctx, `INSERT INTO space_automod_rules(
			id,space_id,name,enabled,trigger_kind,keywords,mention_limit,spam_count,spam_window_seconds,
			check_profiles,action_block,action_alert_conversation_id,action_timeout_seconds,created_by_user_id
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),$13,$14)
		RETURNING id,space_id,name,enabled,trigger_kind,keywords,mention_limit,spam_count,spam_window_seconds,
			check_profiles,action_block,action_alert_conversation_id,action_timeout_seconds,created_at,updated_at`,
			id, spaceID, in.Name, enabled, in.TriggerKind, pq.Array(in.Keywords), in.MentionLimit, in.SpamCount,
			in.SpamWindowSeconds, in.CheckProfiles, in.ActionBlock, in.ActionAlertConversationID, in.ActionTimeoutSeconds, actorID)
		var scanErr error
		created, scanErr = scanAutoModRule(row.Scan)
		if scanErr != nil {
			return scanErr
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "automod.created", id, map[string]any{"rule_name": created.Name})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &created, nil
}

func (db *Database) UpdateSpaceAutoModRule(ctx context.Context, actorID, spaceID, ruleID string, raw SpaceAutoModRuleInput) (*SpaceAutoModRule, error) {
	in, err := normalizeAutoModInput(raw)
	if err != nil {
		return nil, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var updated SpaceAutoModRule
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAutoModManagerTx(ctx, tx, spaceID, actorID); err != nil {
			return err
		}
		if err := validateAlertChannelTx(ctx, tx, spaceID, in.ActionAlertConversationID); err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `UPDATE space_automod_rules SET
			name=$3,enabled=$4,trigger_kind=$5,keywords=$6,mention_limit=$7,spam_count=$8,
			spam_window_seconds=$9,check_profiles=$10,action_block=$11,action_alert_conversation_id=NULLIF($12,''),
			action_timeout_seconds=$13,updated_at=NOW()
			WHERE id=$1 AND space_id=$2
			RETURNING id,space_id,name,enabled,trigger_kind,keywords,mention_limit,spam_count,spam_window_seconds,
			check_profiles,action_block,action_alert_conversation_id,action_timeout_seconds,created_at,updated_at`,
			ruleID, spaceID, in.Name, enabled, in.TriggerKind, pq.Array(in.Keywords), in.MentionLimit,
			in.SpamCount, in.SpamWindowSeconds, in.CheckProfiles, in.ActionBlock, in.ActionAlertConversationID, in.ActionTimeoutSeconds)
		var scanErr error
		updated, scanErr = scanAutoModRule(row.Scan)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if scanErr != nil {
			return scanErr
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "automod.updated", ruleID, map[string]any{"rule_name": updated.Name})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

func (db *Database) DeleteSpaceAutoModRule(ctx context.Context, actorID, spaceID, ruleID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAutoModManagerTx(ctx, tx, spaceID, actorID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_automod_rules WHERE id=$1 AND space_id=$2`, ruleID, spaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "automod.deleted", ruleID, map[string]any{})
		return err
	})
}
