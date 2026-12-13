package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const QueueRefusedControlOff = "remote_control_off"

var (
	ErrRemoteControlOff = errors.New("that computer doesn't allow control from your other devices")
	ErrAgentOtherDevice = errors.New("this message waits for another of your computers")
	ErrAgentTargetAwake = errors.New("the computer this message waits for is there to run it")

	computerPlatforms = map[string]bool{"macos": true, "windows": true, "linux": true}
)

func agentQueueTargetTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, userID, senderDevice, target string, keepOwn bool) (*string, *string, error) {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		if !keepOwn && channel != nil {
			defDev, defUser, err := channelDefaultDeviceTx(ctx, tx, channel.spaceID, channel.conversationID)
			if err != nil {
				return nil, nil, err
			}
			if defDev != "" {
				if defUser == userID && defDev == senderDevice {
					return nil, nil, nil
				}
				return &defDev, &defUser, nil
			}
		}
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
	if channel == nil {
		return nil, nil, ErrDeviceNotFound
	}
	var hostUserID string
	var takeRuns bool
	err = tx.QueryRowContext(ctx, `SELECT h.user_id,h.take_runs
		FROM space_channel_hosts h
		JOIN space_members sm ON sm.space_id=$1 AND sm.user_id=h.user_id
		WHERE h.conversation_id=$2 AND h.device_id=$3`,
		channel.spaceID, channel.conversationID, target).Scan(&hostUserID, &takeRuns)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrDeviceNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if !takeRuns {
		return nil, nil, ErrChannelHostingOff
	}
	if channel.projectID != "" {
		ok, err := agentProjectMemberTx(ctx, tx, hostUserID, channel.projectID)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return nil, nil, ErrChannelHostingOff
		}
	}
	return &target, &hostUserID, nil
}

func hostAwakeTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) (bool, error) {
	var awake bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM device_presence WHERE user_id=$1 AND device_id=$2)`,
		userID, deviceID).Scan(&awake)
	return awake, err
}

func claimTargetedTx(ctx context.Context, tx *sql.Tx, conversationID, userID string, entry *AgentQueueEntry, connectionID string) error {
	targetOwner := entry.SenderUserID
	if entry.TargetUserID != nil && *entry.TargetUserID != "" {
		targetOwner = *entry.TargetUserID
	}
	if userID == targetOwner {
		var device string
		err := tx.QueryRowContext(ctx, `SELECT device_id FROM device_presence WHERE connection_id=$1 AND user_id=$2`,
			connectionID, userID).Scan(&device)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && device != *entry.Target) {
			return ErrAgentOtherDevice
		}
		if err != nil {
			return err
		}
		if targetOwner != entry.SenderUserID {
			var takeRuns bool
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(take_runs,false) FROM space_channel_hosts
				WHERE conversation_id=$1 AND user_id=$2 AND device_id=$3`, conversationID, userID, *entry.Target).Scan(&takeRuns)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && !takeRuns) {
				return ErrChannelHostingOff
			}
			return err
		}
		return nil
	}
	if entry.Refused != nil {
		return nil
	}
	awake, err := hostAwakeTx(ctx, tx, targetOwner, *entry.Target)
	if err != nil {
		return err
	}
	if awake {
		return ErrAgentTargetAwake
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
		if _, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID); err != nil {
			return err
		}
		picked, pickedUser, err := agentQueueTargetTx(ctx, tx, channel, userID, senderDevice, target, true)
		if err != nil {
			return err
		}
		if out, err = db.scanAgentQueueEntry(tx.QueryRowContext(ctx, `UPDATE space_agent_queue SET target_device_id=$2,target_user_id=$3,target_refused=NULL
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
			WHERE COALESCE(q.target_user_id, q.sender_user_id)=$1 AND q.target_device_id=$2 AND q.target_refused IS NULL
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
