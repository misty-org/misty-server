package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const QueueRefusedControlOff = "remote_control_off"

var (
	ErrAgentEngineNotReady = errors.New("the selected engine is not ready on this host")
	ErrRemoteControlOff    = errors.New("that device doesn't allow control from your other devices")
	ErrAgentOtherDevice    = errors.New("this message waits for another of your devices")
	ErrAgentTargetAwake    = errors.New("the device this message waits for is there to run it")

	computerPlatforms = map[string]bool{"macos": true, "windows": true, "linux": true}
)

func agentQueueTargetTx(ctx context.Context, tx *sql.Tx, userID, senderDevice, target string, keepOwn bool) (*string, *string, error) {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		return nil, nil, nil
	}
	own := target == senderDevice
	if own && !keepOwn {
		return nil, nil, nil
	}
	if !ValidDeviceID(target) {
		return nil, nil, ErrSpaceInvalid
	}
	var platform string
	var remote bool
	err := tx.QueryRowContext(ctx, `SELECT platform,remote_control FROM account_devices WHERE user_id=$1 AND device_id=$2`,
		userID, target).Scan(&platform, &remote)
	if err == nil {
		if !computerPlatforms[platform] {
			return nil, nil, ErrSpaceInvalid
		}
		if !remote && !own {
			return nil, nil, ErrRemoteControlOff
		}
		return &target, &userID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	return nil, nil, ErrDeviceNotFound
}

func claimTargetedTx(ctx context.Context, tx *sql.Tx, userID string, entry *AgentQueueEntry, connectionID string) error {
	if userID != entry.SenderUserID || (entry.TargetUserID != nil && *entry.TargetUserID != userID) {
		return ErrAgentOtherDevice
	}
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT d.remote_control FROM device_presence p
 JOIN account_devices d ON d.device_id=p.device_id AND d.user_id=p.user_id
 WHERE p.connection_id=$1 AND p.user_id=$2 AND p.device_id=$3`, connectionID, userID, *entry.Target).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAgentOtherDevice
	}
	if err != nil {
		return err
	}
	if !enabled || entry.Refused != nil {
		return ErrRemoteControlOff
	}
	return nil
}

func queueHeadTx(ctx context.Context, tx *sql.Tx, threadID string) (string, error) {
	var head string
	err := tx.QueryRowContext(ctx, `SELECT id FROM space_agent_queue WHERE thread_id=$1 ORDER BY position LIMIT 1`, threadID).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return head, err
}

func (db *Database) RetargetAgentQueueEntry(ctx context.Context, userID, spaceID, conversationID, threadID, entryID, senderDevice, target string, conns AgentConnections) (*AgentQueueEntry, error) {
	var out *AgentQueueEntry
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if entry.workflowTimed {
			return ErrSpaceForbidden
		}
		if entry.activeEdit != "" {
			return ErrAgentThreadBusy
		}
		if entry.HostOnly {
			// A host-only prompt must never become an untargeted Desktop
			// prompt. Even the current machine needs remote-control consent.
			if strings.TrimSpace(target) == "" {
				return ErrSpaceInvalid
			}
			senderDevice = ""
		}
		picked, pickedUser, err := agentQueueTargetTx(ctx, tx, userID, senderDevice, target, true)
		if err != nil {
			return err
		}
		if entry.HostOnly {
			env, err := agentEnvironmentTx(ctx, tx, channel, userID, threadID)
			if err != nil {
				return err
			}
			scope, err := agentSessionScopeTx(ctx, tx, channel, userID, threadID)
			if err != nil {
				return err
			}
			if !env.CanRun || (entry.scope != "" && entry.scope != scope) || (env.Revision != 0 && entry.scope == "") {
				return ErrAgentRequestStale
			}
			// A foreground app can advertise different engines from its
			// host. Recheck that particular host when consent is committed.
			var enabled bool
			err = tx.QueryRowContext(ctx, `SELECT d.remote_control FROM device_presence p
				JOIN account_devices d ON d.device_id=p.device_id AND d.user_id=p.user_id
				WHERE p.user_id=$1 AND p.device_id=$2 AND p.role='host' AND $3=ANY(p.ready_engines)
				LIMIT 1 FOR SHARE OF d,p`, userID, picked, env.Engine).Scan(&enabled)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrAgentEngineNotReady
			}
			if err != nil {
				return err
			}
			if !enabled {
				return ErrRemoteControlOff
			}
		}
		if out, err = db.scanAgentQueueEntry(tx.QueryRowContext(ctx, `UPDATE space_agent_queue SET target_device_id=$2::text,target_user_id=$3,target_refused=NULL,local_steer_prompt_id=NULL,target_pinned=($2 IS NOT NULL)
			WHERE id=$1 RETURNING `+agentQueueColumns, entryID, picked, pickedUser)); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
			return err
		}
		head, err := queueHeadTx(ctx, tx, threadID)
		if err != nil || head != entryID {
			return err
		}
		lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
		if err != nil || lease != nil {
			return err
		}
		return announceAgentQueueNextTx(ctx, tx, channel, userID, threadID)
	})
	return out, err
}

func (db *Database) RefuseAgentQueueEntry(ctx context.Context, userID, spaceID, conversationID, threadID, entryID, deviceID, reason string) (*AgentQueueEntry, error) {
	if reason != QueueRefusedControlOff {
		return nil, ErrSpaceInvalid
	}
	var out *AgentQueueEntry
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false)
		if err != nil {
			return err
		}
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID)
		if err != nil {
			return err
		}
		if entry.Target == nil || *entry.Target != deviceID {
			return ErrAgentOtherDevice
		}
		if out, err = db.scanAgentQueueEntry(tx.QueryRowContext(ctx, `UPDATE space_agent_queue SET target_refused=$2
			WHERE id=$1 RETURNING `+agentQueueColumns, entryID, reason)); err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil)
	})
	return out, err
}

func syncTargetedQueueTx(ctx context.Context, tx *sql.Tx, userID, deviceID string, enabled bool) error {
	query := `UPDATE space_agent_queue SET target_refused='remote_control_off'
		WHERE sender_user_id=$1 AND target_device_id=$2 AND target_refused IS NULL RETURNING thread_id`
	if enabled {
		query = `UPDATE space_agent_queue SET target_refused=NULL
			WHERE sender_user_id=$1 AND target_device_id=$2 AND target_refused='remote_control_off' RETURNING thread_id`
	}
	threads, err := queueThreadsTx(ctx, tx, query, userID, deviceID)
	if err != nil {
		return err
	}
	for _, threadID := range threads {
		spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		channel := &agentChannel{spaceID: spaceID, conversationID: conversationID}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
			return err
		}
	}
	return nil
}

func queueThreadsTx(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	threads := []string{}
	for rows.Next() {
		var threadID string
		if err := rows.Scan(&threadID); err != nil {
			rows.Close()
			return nil, err
		}
		if !seen[threadID] {
			seen[threadID] = true
			threads = append(threads, threadID)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return threads, nil
}

func (db *Database) AnnounceTargetedQueueHeads(ctx context.Context, userID, deviceID string, conns AgentConnections) (int, error) {
	announced := 0
	if !ValidDeviceID(deviceID) {
		return 0, nil
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		threads, err := queueThreadsTx(ctx, tx, `SELECT q.thread_id FROM space_agent_queue q
			WHERE q.sender_user_id=$1 AND COALESCE(q.target_user_id, q.sender_user_id)=$1 AND q.target_device_id=$2 AND q.target_refused IS NULL
			AND NOT EXISTS(SELECT 1 FROM space_agent_queue h WHERE h.thread_id=q.thread_id AND h.position<q.position)
			ORDER BY q.thread_id`, userID, deviceID)
		if err != nil {
			return err
		}
		for _, threadID := range threads {
			spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `SELECT 1 FROM space_agent_threads WHERE id=$1 FOR UPDATE`, threadID); err != nil {
				return err
			}
			channel := &agentChannel{spaceID: spaceID, conversationID: conversationID}
			lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
			if err != nil {
				return err
			}
			if lease != nil {
				continue
			}
			if err := announceAgentQueueNextTx(ctx, tx, channel, userID, threadID); err != nil {
				return err
			}
			announced++
		}
		return nil
	})
	return announced, err
}

func (db *Database) SetMainAccountDevice(ctx context.Context, userID, deviceID string) (AccountDevice, error) {
	var stored AccountDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var platform string
		err := tx.QueryRowContext(ctx, `SELECT platform FROM account_devices WHERE user_id=$1 AND device_id=$2`, userID, deviceID).Scan(&platform)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		if !computerPlatforms[platform] {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_devices SET is_main=false WHERE user_id=$1 AND is_main AND device_id<>$2`,
			userID, deviceID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `UPDATE account_devices SET is_main=true WHERE user_id=$1 AND device_id=$2
			RETURNING device_id,name,platform,remote_control,is_main,created_at,last_seen_at`, userID, deviceID).
			Scan(&stored.ID, &stored.Name, &stored.Platform, &stored.RemoteControl, &stored.Main, &stored.CreatedAt, &stored.LastSeenAt)
	})
	return stored, err
}
