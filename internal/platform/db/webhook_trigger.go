package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Access to a private trigger never follows a shared channel or somebody
// else's individual agent. Revalidate the destination for each delivery.
func privateTriggerChannel(ctx context.Context, tx *sql.Tx, user, space, channel string) error {
	ch, err := agentChannelTx(ctx, tx, user, space, channel)
	if err != nil {
		return err
	}
	if !ch.canSend {
		return ch.sendRefused()
	}
	var own bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_conversations WHERE id=$1 AND space_id=$2
  AND kind='agent' AND audience='single' AND created_by_user_id=$3 AND archived_at IS NULL)`, channel, space, user).Scan(&own); err != nil {
		return err
	}
	if !own {
		return ErrSpaceForbidden
	}
	return nil
}

const privateHookColumns = `id,space_id,conversation_id,name,event_types,branch_filter,prompt_template,enabled,last_triggered_at,created_by,created_at,updated_at,target_device_id,filters,config_version`

func readPrivateTrigger(row interface{ Scan(...any) error }) (SpaceWebhook, error) {
	var w SpaceWebhook
	var filters []byte
	var events pq.StringArray
	if err := row.Scan(&w.ID, &w.SpaceID, &w.ConversationID, &w.Name, &events, &w.BranchFilter, &w.PromptTemplate, &w.Enabled, &w.LastTriggeredAt, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt, &w.Target, &filters, &w.ConfigVersion); err != nil {
		return w, err
	}
	w.EventTypes = []string(events)
	return w, json.Unmarshal(filters, &w.Filters)
}

func (d *Database) PrivateTriggers(ctx context.Context, user, space string) ([]SpaceWebhook, error) {
	hooks := []SpaceWebhook{}
	err := d.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, space, user); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+privateHookColumns+` FROM space_webhooks
    WHERE space_id=$1 AND created_by=$2 AND target_device_id IS NOT NULL ORDER BY created_at DESC`, space, user)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			w, err := readPrivateTrigger(rows)
			if err != nil {
				return err
			}
			hooks = append(hooks, w)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		hooks, err = visibleAutomationsTx(ctx, tx, user, space, hooks, func(w SpaceWebhook) string { return w.ConversationID })
		return err
	})
	return hooks, err
}

func (d *Database) SavePrivateTrigger(ctx context.Context, user, space string, in SpaceWebhookInput) (SpaceWebhook, error) {
	var out SpaceWebhook
	in.Name = strings.TrimSpace(in.Name)
	in.PromptTemplate = strings.TrimSpace(in.PromptTemplate)
	in.BranchFilter = strings.TrimSpace(in.BranchFilter)
	in.Target = strings.ToLower(strings.TrimSpace(in.Target))
	if in.Secret != "" || in.Name == "" || utf8.RuneCountInString(in.Name) > 120 || in.PromptTemplate == "" || utf8.RuneCountInString(in.PromptTemplate) > 4000 ||
		!validWebhookFilters(in.Filters) || !validWebhookTemplate(in.PromptTemplate) || len(in.EventTypes) > 32 || utf8.RuneCountInString(in.BranchFilter) > 256 ||
		strings.Contains(strings.TrimSuffix(in.BranchFilter, "*"), "*") || (in.Enabled && in.Target == "") || (in.Target != "" && !ValidDeviceID(in.Target)) {
		return out, ErrSpaceInvalid
	}
	for _, event := range in.EventTypes {
		if event != "*" && !webhookEvent.MatchString(event) {
			return out, ErrSpaceInvalid
		}
	}
	if in.EventTypes == nil {
		in.EventTypes = []string{}
	}
	create := in.ID == ""
	if create {
		in.ID = "wh_" + uuid.NewString()
	}
	var key string
	var sealed []byte
	if create || in.Rotate {
		key = randomHexSecret(32)
		var err error
		sealed, err = d.sealAtRest("space_webhooks", "secret_sealed", in.ID, []byte(key))
		if err != nil {
			return out, err
		}
	}
	err := d.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, user); err != nil {
			return err
		}
		if !create {
			prior, err := readPrivateTrigger(tx.QueryRowContext(ctx, `SELECT `+privateHookColumns+` FROM space_webhooks
     WHERE id=$1 AND space_id=$2 AND created_by=$3 AND target_device_id IS NOT NULL FOR UPDATE`, in.ID, space, user))
			if errors.Is(err, sql.ErrNoRows) {
				return ErrWebhookNotFound
			}
			if err != nil {
				return err
			}
			if prior.ConfigVersion != in.IfVersion {
				return ErrScheduleChanged
			}
			if in.Filters == nil {
				in.Filters = prior.Filters
			}
		}
		if in.Filters == nil {
			in.Filters = []WebhookFilter{}
		}
		filters, err := json.Marshal(in.Filters)
		if err != nil {
			return err
		}
		if err := privateTriggerChannel(ctx, tx, user, space, in.ConversationID); err != nil {
			return err
		}
		if in.Enabled {
			if _, _, err := agentQueueTargetTx(ctx, tx, user, "", in.Target, false); err != nil {
				return err
			}
		}
		params := []any{in.ID, space, in.ConversationID, in.Name, sealed, pq.Array(in.EventTypes), in.BranchFilter, in.PromptTemplate, in.Enabled, user, in.Target, string(filters)}
		query := `INSERT INTO space_webhooks(id,space_id,conversation_id,name,secret_sealed,event_types,branch_filter,prompt_template,enabled,created_by,target_device_id,filters)
    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`
		if !create {
			query = `UPDATE space_webhooks SET conversation_id=$3,name=$4,secret_sealed=COALESCE($5,secret_sealed),event_types=$6,
     branch_filter=$7,prompt_template=$8,enabled=$9,target_device_id=$11,filters=$12,updated_at=now(),config_version=gen_random_uuid()
     WHERE id=$1 AND space_id=$2 AND created_by=$10 AND target_device_id IS NOT NULL`
		}
		out, err = readPrivateTrigger(tx.QueryRowContext(ctx, query+" RETURNING "+privateHookColumns, params...))
		return err
	})
	if err != nil {
		return SpaceWebhook{}, err
	}
	out.Secret = key
	return out, nil
}

func (d *Database) DeletePrivateTrigger(ctx context.Context, user, space, id, version string) error {
	return d.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, space, user); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM space_webhooks WHERE id=$1 AND space_id=$2 AND created_by=$3
     AND config_version::text=$4 AND target_device_id IS NOT NULL`, id, space, user, version)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return ErrScheduleChanged
		}
		return nil
	})
}

// Verify, deduplicate and enqueue under one lock. A failed dispatch never
// consumes a delivery. Only the selected computer may claim a private run.
func (d *Database) TriggerSpaceWebhook(ctx context.Context, id, event, branch, signature string, raw []byte) (string, bool, error) {
	var thread string
	err := d.serviceTx(ctx, func(tx *sql.Tx) error {
		var w SpaceWebhook
		var sealed, filters []byte
		var events pq.StringArray
		var host *string
		err := tx.QueryRowContext(ctx, `SELECT space_id,conversation_id,name,secret_sealed,event_types,branch_filter,prompt_template,enabled,created_by,target_device_id,filters
     FROM space_webhooks WHERE id=$1 FOR UPDATE`, id).Scan(&w.SpaceID, &w.ConversationID, &w.Name, &sealed, &events, &w.BranchFilter, &w.PromptTemplate, &w.Enabled, &w.CreatedBy, &host, &filters)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWebhookNotFound
		}
		if err != nil {
			return err
		}
		if !w.Enabled {
			return ErrWebhookDisabled
		}
		secret, err := d.openAtRest("space_webhooks", "secret_sealed", id, sealed)
		if err != nil {
			return err
		}
		if !VerifyWebhookSignature(string(secret), raw, signature) {
			return ErrWebhookSignature
		}
		if !WebhookMatchesFilters(events, w.BranchFilter, event, branch) {
			return nil
		}
		var prompt string
		if host != nil {
			if !webhookEvent.MatchString(event) || *host == "" {
				return ErrSpaceInvalid
			}
			if err := json.Unmarshal(filters, &w.Filters); err != nil {
				return err
			}
			var matched bool
			prompt, matched = privateWebhookPrompt(w.PromptTemplate, event, raw, w.Filters)
			if !matched {
				return nil
			}
			if err := requireActiveAccountTx(ctx, tx, w.CreatedBy); err != nil {
				return err
			}
			if err := privateTriggerChannel(ctx, tx, w.CreatedBy, w.SpaceID, w.ConversationID); err != nil {
				return err
			}
			if _, _, err := agentQueueTargetTx(ctx, tx, w.CreatedBy, "", *host, false); err != nil {
				return err
			}
			w.Target = *host
			digest := sha256.Sum256(raw)
			if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_receipts WHERE (webhook_id,body_hash) IN
     (SELECT webhook_id,body_hash FROM webhook_receipts WHERE accepted_at<=now()-interval '24 hours' ORDER BY accepted_at LIMIT 100 FOR UPDATE SKIP LOCKED)`); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO webhook_receipts(webhook_id,body_hash) VALUES ($1,$2)
    ON CONFLICT (webhook_id,body_hash) DO UPDATE SET accepted_at=now() WHERE webhook_receipts.accepted_at<=now()-interval '24 hours'`, id, digest[:])
			if err != nil {
				return err
			}
			if n, _ := result.RowsAffected(); n == 0 {
				return nil
			}
		} else {
			prompt = RenderWebhookPrompt(w.PromptTemplate, event, raw)
		}
		thread, err = d.dispatchAutomationTx(ctx, tx, w.CreatedBy, w.SpaceID, w.ConversationID, fmt.Sprintf("%s (%s)", w.Name, event), prompt, w.Target, "auto_"+uuid.NewString())
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_webhooks SET last_triggered_at=now(),updated_at=now() WHERE id=$1`, id)
		return err
	})
	if err != nil {
		return "", false, err
	}
	return thread, thread != "", nil
}
