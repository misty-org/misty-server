package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Ephemeral delivery between realtime instances. Durable approvals use the
// decision outbox instead. Only opaque relay IDs enter LISTEN/NOTIFY.
type AgentRelay struct {
	Kind, Thread, Actor, Connection, Message string
	Readers                                  []string
	Body                                     []byte
}

func (db *Database) RelayAgentFrame(ctx context.Context, origin string, frame AgentRelay) error {
	if origin == "" || frame.Actor == "" || frame.Thread == "" || len(frame.Body) == 0 {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var destinations []string
		var err error
		switch frame.Kind {
		case "stop", "steer":
			dest := AgentConnectionInstance(frame.Connection)
			if dest == "" || dest == origin || frame.Message == "" {
				return ErrSpaceInvalid
			}
			destinations = []string{dest}
		case "stream", "receipt":
			readers := frame.Readers
			if frame.Kind == "receipt" {
				readers = []string{frame.Actor}
			}
			destinations, err = idsTx(ctx, tx, `SELECT DISTINCT instance_id FROM device_presence WHERE instance_id<>$1 AND role='app' AND user_id=ANY($2::text[])`, origin, pq.Array(readers))
			if err != nil || len(destinations) == 0 {
				return err
			}
			if frame.Kind == "stream" {
				err = tx.QueryRowContext(ctx, `SELECT message_id FROM space_agent_leases WHERE thread_id=$1 AND user_id=$2 AND connection_id=$3 AND stopped_by IS NULL AND message_id IS NOT NULL`, frame.Thread, frame.Actor, frame.Connection).Scan(&frame.Message)
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
			}
		default:
			return ErrSpaceInvalid
		}
		for _, dest := range destinations {
			id := uuid.NewString()
			sealed, err := db.sealAtRest("agent_realtime_relay", "body", id, frame.Body)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO agent_realtime_relay(id,origin,destination,thread_id,actor_id,connection_id,message_id,kind,body)
     VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, origin, dest, frame.Thread, frame.Actor, frame.Connection, frame.Message, frame.Kind, sealed); err != nil {
				return err
			}
			if err = notifySpaceControlTx(ctx, tx, map[string]any{"kind": "agent_relay", "destination": dest, "relay_id": id}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *Database) TakeAgentFrame(ctx context.Context, dest, id string) (AgentRelay, error) {
	var f AgentRelay
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var sealed []byte
		err := tx.QueryRowContext(ctx, `DELETE FROM agent_realtime_relay WHERE id=$1 AND destination=$2 AND expires_at>now()
   RETURNING kind,thread_id,actor_id,connection_id,message_id,body`, id, dest).Scan(&f.Kind, &f.Thread, &f.Actor, &f.Connection, &f.Message, &sealed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if f.Kind == "receipt" {
			space, conversation, err := agentThreadPlaceTx(ctx, tx, f.Thread)
			if err != nil {
				return err
			}
			if _, _, err = agentThreadAccessTx(ctx, tx, f.Actor, space, conversation, f.Thread, false); err != nil {
				return err
			}
			f.Readers = []string{f.Actor}
		} else {
			ch, l, err := controlLeaseTx(ctx, tx, f.Actor, f.Thread, f.Kind == "stop")
			if err != nil {
				return err
			}
			if l.connectionID != f.Connection || l.messageID != f.Message || l.userID != f.Actor || (f.Kind == "stop" && !l.stoppedBy.Valid) {
				return ErrAgentRequestStale
			}
			if f.Kind == "stream" {
				f.Readers, err = verifiedRunReadersTx(ctx, tx, ch, f.Thread, l)
				if err != nil {
					return err
				}
			}
		}
		f.Body, err = db.openAtRest("agent_realtime_relay", "body", id, sealed)
		return err
	})
	if err != nil {
		return AgentRelay{}, err
	}
	return f, nil
}
