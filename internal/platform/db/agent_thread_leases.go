package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

type agentLease struct {
	userID, connectionID, messageID string
	turnID, stoppedBy               sql.NullString
	importing, moving               bool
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
	err := tx.QueryRowContext(ctx, `SELECT user_id,connection_id,COALESCE(message_id,''),turn_id,stopped_by,import,move
		FROM space_agent_leases WHERE thread_id=$1`, threadID).
		Scan(&lease.userID, &lease.connectionID, &lease.messageID, &lease.turnID, &lease.stoppedBy, &lease.importing, &lease.moving)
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
	return nil, recordAgentThreadEventTx(ctx, tx, channel, "", "agent_thread.lease", threadID, map[string]any{"user_id": nil})
}

func grantAgentLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID, userID, connectionID, messageID string) error {
	var deviceID sql.NullString
	if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_leases(thread_id,user_id,connection_id,message_id,device_id)
		VALUES($1,$2,$3,$4,(SELECT p.device_id FROM device_presence p WHERE p.connection_id=$3 AND p.user_id=$2))
		RETURNING device_id`, threadID, userID, connectionID, messageID).Scan(&deviceID); err != nil {
		return err
	}
	fields := map[string]any{"user_id": userID, "device_id": nil}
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
	err := tx.QueryRowContext(ctx, `SELECT id,sender_user_id,target_device_id,target_user_id FROM space_agent_queue WHERE thread_id=$1 ORDER BY position LIMIT 1`, threadID).
		Scan(&entryID, &senderID, &target, &targetUser)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	fields := map[string]any{"entry_id": entryID, "sender_user_id": senderID, "target_device_id": nil, "target_user_id": nil}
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

func (db *Database) StopAgentTurn(ctx context.Context, userID, threadID string) (string, error) {
	connectionID := ""
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		var runnerID, senderID string
		err = tx.QueryRowContext(ctx, `SELECT l.user_id,COALESCE(m.sender_user_id,'') FROM space_agent_leases l
			LEFT JOIN space_agent_messages m ON m.id=l.message_id WHERE l.thread_id=$1 FOR UPDATE OF l`, threadID).
			Scan(&runnerID, &senderID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if userID != runnerID && userID != senderID {
			return ErrSpaceForbidden
		}
		return tx.QueryRowContext(ctx, `UPDATE space_agent_leases SET stopped_by=COALESCE(stopped_by,$2) WHERE thread_id=$1 RETURNING connection_id`,
			threadID, userID).Scan(&connectionID)
	})
	return connectionID, err
}

func (db *Database) AnswerAgentRequest(ctx context.Context, userID, threadID string) (string, error) {
	connectionID := ""
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		var runnerID, senderID string
		err = tx.QueryRowContext(ctx, `SELECT l.user_id,COALESCE(m.sender_user_id,''),l.connection_id FROM space_agent_leases l
			LEFT JOIN space_agent_messages m ON m.id=l.message_id WHERE l.thread_id=$1`, threadID).
			Scan(&runnerID, &senderID, &connectionID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if userID == runnerID || userID == senderID {
			return nil
		}
		permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) || !permissions.Has(PermissionAgentsApprove) {
			return ErrSpaceForbidden
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return connectionID, nil
}

func syncAgentThreadStorageTx(ctx context.Context, tx *sql.Tx, spaceID, threadID, userID string) error {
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
