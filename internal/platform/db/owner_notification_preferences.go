package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	PushCodeSharedWaiting = "shared_waiting"

	NotificationSeverityNeedsAction = "needs_action"
	NotificationSeverityFailure     = "failure"
	NotificationSeverityDone        = "done"
	NotificationSeverityInfo        = "info"
)

type NotificationSeverities struct {
	NeedsAction bool `json:"needs_action"`
	Failure     bool `json:"failure"`
	Done        bool `json:"done"`
	Info        bool `json:"info"`
}

func DefaultNotificationSeverities() NotificationSeverities {
	return NotificationSeverities{
		NeedsAction: true,
		Failure:     true,
		Done:        true,
		Info:        true,
	}
}

func (s NotificationSeverities) Allows(severity string) bool {
	switch strings.TrimSpace(severity) {
	case NotificationSeverityNeedsAction:
		return s.NeedsAction
	case NotificationSeverityFailure:
		return s.Failure
	case NotificationSeverityDone:
		return s.Done
	case NotificationSeverityInfo:
		return s.Info
	default:
		return s.NeedsAction
	}
}

type HostNotificationPreference struct {
	HostDeviceID string                 `json:"host_device_id"`
	Severities   NotificationSeverities `json:"severities"`
	UpdatedAt    time.Time              `json:"updated_at"`
}

type OwnerNotificationPreferences struct {
	Default     NotificationSeverities            `json:"default"`
	Hosts       map[string]NotificationSeverities `json:"hosts"`
	Preferences []HostNotificationPreference      `json:"preferences"`
}

func parseSeveritiesJSON(raw []byte, fallback NotificationSeverities) NotificationSeverities {
	out := fallback
	if len(raw) == 0 {
		return out
	}
	var obj map[string]bool
	if err := json.Unmarshal(raw, &obj); err != nil {
		return out
	}
	if v, ok := obj[NotificationSeverityNeedsAction]; ok {
		out.NeedsAction = v
	}
	if v, ok := obj[NotificationSeverityFailure]; ok {
		out.Failure = v
	}
	if v, ok := obj[NotificationSeverityDone]; ok {
		out.Done = v
	}
	if v, ok := obj[NotificationSeverityInfo]; ok {
		out.Info = v
	}
	return out
}

func validHostDevicePrefKey(hostDeviceID string) bool {
	if len(hostDeviceID) > 128 {
		return false
	}
	for _, r := range hostDeviceID {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

func (db *Database) ListOwnerNotificationPreferences(ctx context.Context, userID string) (*OwnerNotificationPreferences, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrSpaceForbidden
	}
	out := &OwnerNotificationPreferences{
		Default:     DefaultNotificationSeverities(),
		Hosts:       map[string]NotificationSeverities{},
		Preferences: []HostNotificationPreference{},
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT host_device_id, severities_json, updated_at
			FROM owner_notification_preferences
			WHERE owner_user_id=$1
			ORDER BY host_device_id ASC`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hostID string
			var raw []byte
			var updatedAt time.Time
			if err := rows.Scan(&hostID, &raw, &updatedAt); err != nil {
				return err
			}
			sev := parseSeveritiesJSON(raw, DefaultNotificationSeverities())
			out.Preferences = append(out.Preferences, HostNotificationPreference{
				HostDeviceID: hostID,
				Severities:   sev,
				UpdatedAt:    updatedAt,
			})
			if hostID == "" {
				out.Default = sev
			} else {
				out.Hosts[hostID] = sev
			}
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerNotificationPreference(
	ctx context.Context,
	userID, hostDeviceID string,
	severities NotificationSeverities,
) (*HostNotificationPreference, error) {
	hostDeviceID = strings.TrimSpace(hostDeviceID)
	if strings.TrimSpace(userID) == "" || !validHostDevicePrefKey(hostDeviceID) {
		return nil, ErrSpaceInvalid
	}
	encoded, err := json.Marshal(severities)
	if err != nil {
		return nil, err
	}
	out := &HostNotificationPreference{
		HostDeviceID: hostDeviceID,
		Severities:   severities,
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO owner_notification_preferences(owner_user_id, host_device_id, severities_json, updated_at)
			VALUES($1, $2, $3::jsonb, now())
			ON CONFLICT (owner_user_id, host_device_id)
			DO UPDATE SET severities_json=EXCLUDED.severities_json, updated_at=now()
			RETURNING updated_at`, userID, hostDeviceID, string(encoded)).Scan(&out.UpdatedAt)
	})
	return out, err
}

func (db *Database) DeleteOwnerNotificationPreference(ctx context.Context, userID, hostDeviceID string) error {
	hostDeviceID = strings.TrimSpace(hostDeviceID)
	if strings.TrimSpace(userID) == "" || hostDeviceID == "" || !validHostDevicePrefKey(hostDeviceID) {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM owner_notification_preferences
			WHERE owner_user_id=$1 AND host_device_id=$2`, userID, hostDeviceID)
		return err
	})
}

// QueueAgentsPushWithSeverity enforces per-owner, per-host notification severity preferences
// (`needs_action`, `failure`, `done`, `info`) before queueing a push notification to the owner's phones.
func (db *Database) QueueAgentsPushWithSeverity(
	ctx context.Context,
	userID, hostDeviceID, severity string,
	message PushMessage,
) error {
	body, err := pushParts(message)
	if err != nil {
		return err
	}
	severity = strings.TrimSpace(severity)
	if severity == "" {
		severity = NotificationSeverityNeedsAction
	}
	needsYou := severity == NotificationSeverityNeedsAction || severity == NotificationSeverityFailure
	wait := finishedWait
	if needsYou {
		wait = needsYouWait
	}
	hostDeviceID = strings.TrimSpace(hostDeviceID)
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		// Check explicit owner_notification_preferences (host override first, then account default).
		var raw []byte
		prefErr := tx.QueryRowContext(ctx, `SELECT severities_json FROM owner_notification_preferences
			WHERE owner_user_id=$1 AND host_device_id IN ($2, '')
			ORDER BY CASE WHEN host_device_id=$2 AND $2<>'' THEN 0 ELSE 1 END
			LIMIT 1`, userID, hostDeviceID).Scan(&raw)
		if prefErr != nil && !errors.Is(prefErr, sql.ErrNoRows) {
			return prefErr
		}
		if prefErr == nil {
			prefs := parseSeveritiesJSON(raw, DefaultNotificationSeverities())
			if !prefs.Allows(severity) {
				return nil
			}
		}
		_, err := tx.ExecContext(ctx, `WITH due AS (
				SELECT t.id,now()+make_interval(secs => $8) AS at FROM session_push_targets t
				JOIN sessions s ON s.token_hash=t.session_hash AND s.user_id=t.user_id
				LEFT JOIN session_push_filters f ON f.session_hash=t.session_hash
				WHERE t.user_id=$6 AND t.kind=ANY($5)
					AND s.expires_at>now() AND s.last_used_at>now()-make_interval(secs => $9)
					AND (COALESCE(f.agents,'all')='all' OR ($7 AND f.agents='needs_you'))
			)`+joinWaitingPush,
			message.PushCollapse(), message.PushCode(), string(body), message.PushExpiry().Seconds(), pq.Array(message.PushKinds()),
			userID, needsYou, wait.Seconds(), accounts.SessionIdleTTL.Seconds())
		return err
	})
}

type SharedWaitingAlertInput struct {
	TurnID        string
	ChatID        string
	TargetUserIDs []string
	Reason        string
}

// NotifySharedWorkspaceWaiting records a realtime Space waiting alert and queues phone pushes
// (`needs_action`) to teammates waiting on or participating in a shared workspace (TEAM-17, TEAM-43).
func (db *Database) NotifySharedWorkspaceWaiting(
	ctx context.Context,
	actorUserID, spaceID, workspaceID string,
	input SharedWaitingAlertInput,
	message PushMessage,
) error {
	body, err := pushParts(message)
	if err != nil {
		return err
	}
	cleanTargets := make([]string, 0, len(input.TargetUserIDs))
	seenTargets := map[string]bool{}
	for _, id := range input.TargetUserIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seenTargets[id] {
			seenTargets[id] = true
			cleanTargets = append(cleanTargets, id)
		}
	}
	turnID := strings.TrimSpace(input.TurnID)
	reason := strings.TrimSpace(input.Reason)
	if len(reason) > 200 {
		reason = reason[:200]
	}

	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSharedWorkspaceAccessTx(ctx, tx, spaceID, workspaceID, actorUserID); err != nil {
			return err
		}
		var workspaceName, actorName string
		if err := tx.QueryRowContext(ctx, `SELECT w.name, COALESCE(u.username,'')
			FROM space_shared_workspaces w
			LEFT JOIN users u ON u.id=$3
			WHERE w.id=$1 AND w.space_id=$2`, workspaceID, spaceID, actorUserID).Scan(&workspaceName, &actorName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}

		// Look up the waiting turn's owner (when turnID is supplied) so they are targeted when appropriate.
		var turnOwnerID string
		if turnID != "" {
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(user_id,'')
				FROM space_shared_turns
				WHERE id=$1 AND workspace_id=$2`, turnID, workspaceID).Scan(&turnOwnerID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		// Determine recipient user IDs strictly among Space members who can see this workspace.
		var recipientIDs []string
		if len(cleanTargets) > 0 {
			rows, err := tx.QueryContext(ctx, `SELECT sm.user_id
				FROM space_members sm
				WHERE sm.space_id=$1
				  AND sm.user_id=ANY($3)
				  AND misty_sees_shared_workspace($2, sm.user_id)
				ORDER BY sm.user_id`, spaceID, workspaceID, pq.Array(cleanTargets))
			if err != nil {
				return err
			}
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					rows.Close()
					return err
				}
				recipientIDs = append(recipientIDs, uid)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		} else {
			includeActor := turnOwnerID != "" && turnOwnerID == actorUserID
			rows, err := tx.QueryContext(ctx, `SELECT sm.user_id
				FROM space_members sm
				WHERE sm.space_id=$1
				  AND misty_sees_shared_workspace($2, sm.user_id)
				  AND ($4 OR sm.user_id<>$3)
				  AND (
				      ($5<>'' AND sm.user_id=$5)
				      OR EXISTS(SELECT 1 FROM space_shared_members m WHERE m.workspace_id=$2 AND m.user_id=sm.user_id)
				      OR EXISTS(SELECT 1 FROM space_shared_turns t WHERE t.workspace_id=$2 AND t.user_id=sm.user_id AND t.state IN ('running','queued'))
				  )
				ORDER BY sm.user_id`, spaceID, workspaceID, actorUserID, includeActor, turnOwnerID)
			if err != nil {
				return err
			}
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					rows.Close()
					return err
				}
				recipientIDs = append(recipientIDs, uid)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}

		// Broadcast realtime Space event (filtered per-member via misty_sees_shared_workspace)
		// so eligible teammates' desktops record it in their Notification Centre.
		payloadTargets := recipientIDs
		if payloadTargets == nil {
			payloadTargets = []string{}
		}
		payload := map[string]any{
			"workspace_id":    workspaceID,
			"workspace_name":  workspaceName,
			"chat_id":         strings.TrimSpace(input.ChatID),
			"turn_id":         turnID,
			"actor_user_id":   actorUserID,
			"actor_name":      actorName,
			"target_user_ids": payloadTargets,
			"reason":          reason,
			"waiting":         true,
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorUserID, "shared_workspace.changed", workspaceID, payload); err != nil {
			return err
		}
		if len(recipientIDs) == 0 {
			return nil
		}

		// Filter out users who explicitly disabled `needs_action` in their default notification preferences.
		allowed := make([]string, 0, len(recipientIDs))
		for _, uid := range recipientIDs {
			var raw []byte
			prefErr := tx.QueryRowContext(ctx, `SELECT severities_json FROM owner_notification_preferences
				WHERE owner_user_id=$1 AND host_device_id='' LIMIT 1`, uid).Scan(&raw)
			if prefErr == nil {
				if !parseSeveritiesJSON(raw, DefaultNotificationSeverities()).NeedsAction {
					continue
				}
			} else if !errors.Is(prefErr, sql.ErrNoRows) {
				return prefErr
			}
			allowed = append(allowed, uid)
		}
		if len(allowed) == 0 {
			return nil
		}

		_, err = tx.ExecContext(ctx, `WITH due AS (
				SELECT t.id, now() + make_interval(secs => $8) AS at
				FROM session_push_targets t
				JOIN sessions s ON s.token_hash = t.session_hash AND s.user_id = t.user_id
				LEFT JOIN session_push_filters f ON f.session_hash = t.session_hash
				WHERE t.user_id = ANY($7)
				  AND t.kind = ANY($5)
				  AND s.expires_at > now()
				  AND s.last_used_at > now() - make_interval(secs => $9)
				  AND COALESCE(f.agents, 'all') <> 'off'
				  AND NOT ($6 = ANY(COALESCE(f.muted, '{}')))
			)`+joinWaitingPush,
			message.PushCollapse(), message.PushCode(), string(body), message.PushExpiry().Seconds(), pq.Array(message.PushKinds()),
			spaceID, pq.Array(allowed),
			aimedWait.Seconds(), accounts.SessionIdleTTL.Seconds())
		return err
	})
}
