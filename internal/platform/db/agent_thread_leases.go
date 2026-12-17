package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

type agentLease struct {
	userID, connectionID, messageID, scope string
	turnID, stoppedBy                      sql.NullString
	importing, moving, host                bool
	device                                 sql.NullString
}

func AgentConnectionInstance(connectionID string) string {
	instance, _, found := strings.Cut(connectionID, ".")
	if !found {
		return ""
	}
	return instance
}

func AgentRealtimeInstanceLock(instance string) string {
	return agentRealtimeInstancePrefix + instance
}

func agentLeaseTx(ctx context.Context, tx *sql.Tx, threadID string) (*agentLease, error) {
	lease := &agentLease{}
	err := tx.QueryRowContext(ctx, `SELECT user_id,connection_id,COALESCE(message_id,''),turn_id,stopped_by,import,move,session_scope,host_required,device_id
		FROM space_agent_leases WHERE thread_id=$1`, threadID).
		Scan(&lease.userID, &lease.connectionID, &lease.messageID, &lease.turnID, &lease.stoppedBy, &lease.importing, &lease.moving, &lease.scope, &lease.host, &lease.device)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return lease, err
}

func agentLeaseStaleTx(ctx context.Context, tx *sql.Tx, lease *agentLease, conns AgentConnections) (bool, error) {
	if conns != nil {
		if local, live := conns.Holder(lease.connectionID); local {
			return !live, nil
		}
	}
	instance := AgentConnectionInstance(lease.connectionID)
	if instance == "" {
		return true, nil
	}
	var free bool
	err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, AgentRealtimeInstanceLock(instance)).Scan(&free)
	return free, err
}

func liveAgentLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID string, conns AgentConnections) (*agentLease, error) {
	lease, err := agentLeaseTx(ctx, tx, threadID)
	if err != nil || lease == nil {
		return lease, err
	}
	stale, err := agentLeaseStaleTx(ctx, tx, lease, conns)
	if err != nil || !stale {
		return lease, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_agent_leases WHERE thread_id=$1`, threadID); err != nil {
		return nil, err
	}
	if err := clearWaitingPushTx(ctx, tx, threadID); err != nil {
		return nil, err
	}
	return nil, recordAgentThreadEventTx(ctx, tx, channel, "", "agent_thread.lease", threadID, map[string]any{"user_id": nil})
}

func grantAgentLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID, userID, connectionID, messageID, scope, engine string, hostOnly bool) error {
	// Serialize host grants with consent revocation. A host disconnected
	// after claiming cannot retain a lease by re-enabling remote control.
	var enabled, ready bool
	err := tx.QueryRowContext(ctx, `SELECT d.remote_control,$3=ANY(p.ready_engines) FROM account_devices d JOIN device_presence p
      ON p.device_id=d.device_id AND p.user_id=d.user_id
      WHERE p.user_id=$1 AND p.connection_id=$2 AND p.role='host' FOR SHARE OF d,p`, userID, connectionID, engine).Scan(&enabled, &ready)
	if hostOnly && errors.Is(err, sql.ErrNoRows) {
		return ErrAgentOtherDevice
	}
	if err == nil && !enabled {
		return ErrRemoteControlOff
	}
	if err == nil && !ready {
		return ErrAgentEngineNotReady
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var deviceID sql.NullString
	if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_leases(thread_id,user_id,connection_id,message_id,device_id,session_scope,host_required)
		VALUES($1,$2,$3,$4,(SELECT p.device_id FROM device_presence p WHERE p.connection_id=$3 AND p.user_id=$2),$5,EXISTS(SELECT FROM device_presence WHERE connection_id=$3 AND user_id=$2 AND role='host'))
		RETURNING device_id`, threadID, userID, connectionID, messageID, scope).Scan(&deviceID); err != nil {
		return err
	}
	fields := map[string]any{"user_id": userID, "device_id": nil, "run_sender_user_id": userID, "run_message_id": messageID}
	if deviceID.Valid {
		fields["device_id"] = deviceID.String
	}
	return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.lease", threadID, fields)
}

func grantAgentImportLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID, userID, connectionID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_leases(thread_id,user_id,connection_id,message_id,import) VALUES($1,$2,$3,NULL,TRUE)`,
		threadID, userID, connectionID); err != nil {
		return err
	}
	return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.lease", threadID, map[string]any{"user_id": userID})
}

func announceAgentQueueNextTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, actorID, threadID string) error {
	var entryID, senderID string
	var target, targetUser sql.NullString
	var hostOnly, editing, timed bool
	err := tx.QueryRowContext(ctx, `SELECT id,sender_user_id,target_device_id,target_user_id,host_only,COALESCE(edit_hold_until>clock_timestamp(),false),workflow_timed FROM space_agent_queue WHERE thread_id=$1 ORDER BY position LIMIT 1`, threadID).
		Scan(&entryID, &senderID, &target, &targetUser, &hostOnly, &editing, &timed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if editing || (targetUser.Valid && targetUser.String != senderID) {
		return nil
	}
	fields := map[string]any{"host_only": hostOnly, "entry_id": entryID, "sender_user_id": senderID, "target_device_id": nil, "target_user_id": nil}
	if timed {
		fields["workflow_timeouts"] = true
	}
	if target.Valid {
		fields["target_device_id"] = target.String
	}
	if targetUser.Valid {
		fields["target_user_id"] = targetUser.String
	}
	return recordAgentThreadEventTx(ctx, tx, channel, actorID, "agent_thread.queue_next", threadID, fields)
}

func releaseAgentLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, actorID, threadID, connectionID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM space_agent_leases WHERE thread_id=$1 AND connection_id=$2`, threadID, connectionID)
	if err != nil {
		return false, err
	}
	if gone, _ := res.RowsAffected(); gone == 0 {
		return false, nil
	}
	if err := clearWaitingPushTx(ctx, tx, threadID); err != nil {
		return false, err
	}
	if err := recordAgentThreadEventTx(ctx, tx, channel, actorID, "agent_thread.lease", threadID, map[string]any{"user_id": nil}); err != nil {
		return false, err
	}
	return true, announceAgentQueueNextTx(ctx, tx, channel, actorID, threadID)
}

func (db *Database) ReleaseAgentLease(ctx context.Context, threadID, connectionID string) (bool, error) {
	released := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
		if errors.Is(err, ErrSpaceNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM space_agent_threads WHERE id=$1 FOR UPDATE`, threadID); err != nil {
			return err
		}
		released, err = releaseAgentLeaseTx(ctx, tx, &agentChannel{spaceID: spaceID, conversationID: conversationID}, "", threadID, connectionID)
		return err
	})
	return released, err
}

func (db *Database) ReleaseHeldAgentLease(ctx context.Context, userID, spaceID, conversationID, threadID, connectionID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		lease, err := agentLeaseTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if lease == nil || lease.userID != userID || lease.connectionID != connectionID {
			return ErrAgentNotRunner
		}
		_, err = releaseAgentLeaseTx(ctx, tx, channel, userID, threadID, connectionID)
		return err
	})
}

func (db *Database) ReleaseDeadAgentLeases(ctx context.Context, ownInstance string) ([]string, error) {
	released := []string{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT thread_id,connection_id FROM space_agent_leases ORDER BY thread_id`)
		if err != nil {
			return err
		}
		type held struct{ threadID, connectionID string }
		leases := []held{}
		for rows.Next() {
			var item held
			if err := rows.Scan(&item.threadID, &item.connectionID); err != nil {
				rows.Close()
				return err
			}
			leases = append(leases, item)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		dead := map[string]bool{}
		for _, lease := range leases {
			instance := AgentConnectionInstance(lease.connectionID)
			if instance == ownInstance {
				continue
			}
			gone, checked := dead[instance]
			if !checked {
				gone = true
				if instance != "" {
					if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, AgentRealtimeInstanceLock(instance)).Scan(&gone); err != nil {
						return err
					}
				}
				dead[instance] = gone
			}
			if !gone {
				continue
			}
			spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, lease.threadID)
			if err != nil {
				return err
			}
			if _, err := releaseAgentLeaseTx(ctx, tx, &agentChannel{spaceID: spaceID, conversationID: conversationID}, "", lease.threadID, lease.connectionID); err != nil {
				return err
			}
			released = append(released, lease.threadID)
		}
		return nil
	})
	return released, err
}

// ControlAgentRun locks the same thread as claim, checkpoint and release.
// Roles that manage the channel do not own the initiating member's run.
func (db *Database) ControlAgentRun(ctx context.Context, userID, threadID, messageID string, stop bool) (string, string, error) {
	if mentionThread(threadID) && !stop {
		return "", "", ErrSpaceForbidden
	}
	var connection, prompt string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, lease, err := controlLeaseTx(ctx, tx, userID, threadID, stop)
		if err != nil {
			return err
		}
		if messageID != "" && messageID != lease.messageID {
			return ErrAgentRequestStale
		}
		prompt, connection = lease.messageID, lease.connectionID
		if stop {
			if _, err = tx.ExecContext(ctx, `UPDATE space_agent_leases SET stopped_by=$2 WHERE thread_id=$1`, threadID, userID); err != nil {
				return err
			}
			return retireAgentRequestsTx(ctx, tx, threadID, "revoked")
		}
		return nil
	})
	return connection, prompt, err
}
func controlLeaseTx(ctx context.Context, tx *sql.Tx, userID, threadID string, stop bool) (*agentChannel, *agentLease, error) {
	spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
	if err != nil {
		return nil, nil, err
	}
	channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
	if err != nil {
		return nil, nil, err
	}
	lease, err := agentLeaseTx(ctx, tx, threadID)
	if err != nil {
		return nil, nil, err
	}
	if lease == nil || lease.messageID == "" || (!stop && lease.stoppedBy.Valid) {
		return nil, nil, ErrSpaceNotFound
	}
	var sender string
	if err = tx.QueryRowContext(ctx, `SELECT sender_user_id FROM space_agent_messages WHERE id=$1 AND thread_id=$2`, lease.messageID, threadID).Scan(&sender); err != nil {
		return nil, nil, err
	}
	if sender != userID || (!stop && (!channel.canSend || lease.userID != sender)) {
		return nil, nil, ErrSpaceForbidden
	}
	if !stop {
		if err = validateAgentRunTx(ctx, tx, channel, threadID, lease); err != nil {
			return nil, nil, err
		}
	}
	return channel, lease, nil
}
func (db *Database) StopAgentTurn(ctx context.Context, userID, threadID string) (string, error) {
	conn, _, err := db.ControlAgentRun(ctx, userID, threadID, "", true)
	return conn, err
}
func (db *Database) AnswerAgentRequest(ctx context.Context, userID, threadID string) (string, error) {
	conn, _, err := db.ControlAgentRun(ctx, userID, threadID, "", false)
	return conn, err
}

func syncAgentThreadStorageTx(ctx context.Context, tx *sql.Tx, spaceID, threadID, userID string) error {
	var personal bool
	if err := tx.QueryRowContext(ctx, `SELECT personal_agent_id IS NOT NULL FROM space_agent_threads WHERE id=$1`, threadID).Scan(&personal); err != nil {
		return err
	}
	if personal {
		return nil
	} // Charged directly to account storage.
	var total int64
	if err := tx.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT sum(octet_length(body)) FROM space_agent_messages WHERE thread_id=$1 AND sender_user_id=$2),0)
		+ COALESCE((SELECT sum(octet_length(body)) FROM space_agent_queue WHERE thread_id=$1 AND sender_user_id=$2),0)
		+ COALESCE((SELECT sum(byte_size) FROM space_agent_thread_chunks WHERE thread_id=$1 AND uploaded_by=$2),0)
		+ COALESCE((SELECT sum(octet_length(body)) FROM space_agent_thread_manifests WHERE thread_id=$1 AND created_by=$2),0)
		+ COALESCE((SELECT CASE WHEN title_by=$2 THEN octet_length(title) ELSE 0 END
		             + CASE WHEN session_by=$2 THEN octet_length(session_state) ELSE 0 END
		            FROM space_agent_threads WHERE id=$1),0)`, threadID, userID).Scan(&total); err != nil {
		return err
	}
	var held int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT logical_bytes FROM space_storage_contributions
		WHERE space_id=$1 AND user_id=$2 AND source_kind='agent_thread' AND source_id=$3 AND state IN ('active','recovery')),0)`,
		spaceID, userID, threadID).Scan(&held); err != nil {
		return err
	}
	if total == held {
		return nil
	}
	if total > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_storage_contributions(id,space_id,user_id,file_id,source_kind,source_id,logical_bytes,state)
			VALUES($1,$2,$3,NULL,'agent_thread',$4,$5,'active')
			ON CONFLICT (space_id,user_id,source_kind,source_id) DO UPDATE SET logical_bytes=EXCLUDED.logical_bytes,state='active',released_at=NULL,updated_at=NOW()`,
			"contribution_"+uuid.NewString(), spaceID, userID, threadID, total); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE space_storage_contributions SET state='released',released_at=NOW(),updated_at=NOW()
		WHERE space_id=$1 AND user_id=$2 AND source_kind='agent_thread' AND source_id=$3 AND state IN ('active','recovery')`,
		spaceID, userID, threadID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_storage_usage SET used_bytes=GREATEST(0,used_bytes+$1),version=version+1,updated_at=NOW() WHERE space_id=$2`,
		total-held, spaceID)
	return err
}

// Device consent is a live grant. Pending queue entries stay pinned, but an
// already running host must acquire a fresh lease after revocation.
func retireDeviceAgentLeasesTx(ctx context.Context, tx *sql.Tx, user, device string) error {
	threads, err := queueThreadsTx(ctx, tx, `SELECT t.id FROM space_agent_threads t JOIN space_agent_leases l ON l.thread_id=t.id
     WHERE l.user_id=$1 AND l.device_id=$2 AND l.host_required ORDER BY t.id FOR UPDATE OF t`, user, device)
	if err != nil {
		return err
	}
	for _, thread := range threads {
		l, err := agentLeaseTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		if l == nil || !l.host || l.userID != user || l.device.String != device {
			continue
		}
		space, channel, err := agentThreadPlaceTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		if err = retireAgentRequestsTx(ctx, tx, thread, "revoked"); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE space_agent_threads SET session_scope=NULL WHERE id=$1`, thread); err != nil {
			return err
		}
		if _, err = releaseAgentLeaseTx(ctx, tx, &agentChannel{spaceID: space, conversationID: channel}, user, thread, l.connectionID); err != nil {
			return err
		}
	}
	return nil
}
