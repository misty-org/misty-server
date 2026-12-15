package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// VoiceAddress is constructed by the server from a fresh LiveKit roster.
// It can never be supplied by the caller of the regular messages endpoint.
type VoiceAddress struct {
	Room, Generation string
	Roster           map[string]string
	Notes            bool
}

type VoiceReview struct {
	Generation   string `json:"generation"`
	Participants int    `json:"participants"`
	Readers      int    `json:"readers"`
	Consented    int    `json:"consented"`
	Mine         bool   `json:"mine"`
	CanAddress   bool   `json:"can_address"`
	ThreadID     string `json:"thread_id"`
	Revision     int64  `json:"revision"`
}

// Invalidate on signed LiveKit events, including a join and leave between
// two client polls which would otherwise produce the original fingerprint.
func (db *Database) ForgetVoiceRoster(ctx context.Context, room string) error {
	space, ch, ok := voiceRoomParts(room)
	if !ok {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM voice_agent_rosters r USING space_conversations c WHERE r.channel_id=c.id AND c.space_id=$1 AND c.id=$2`, space, ch)
		return err
	})
}

func (v VoiceAddress) inspectTx(ctx context.Context, tx *sql.Tx, actor string, env AgentEnvironment, consent *bool) (VoiceReview, error) {
	var out VoiceReview
	space, ch, ok := voiceRoomParts(v.Room)
	if !ok || space != env.SpaceID || env.OwnerKind != "space" || env.State != "enforced" || env.Revision < 1 || v.Roster[actor] == "" {
		return out, ErrSpaceForbidden
	}
	permissions, err := voiceChannelPermissionsTx(ctx, tx, actor, space, ch)
	if err != nil {
		return out, err
	}
	if !permissions.Has(PermissionVoiceConnect) {
		return out, ErrSpaceForbidden
	}
	out.CanAddress = permissions.Has(PermissionVoiceSpeak) && env.CanRun
	out.ThreadID, out.Revision = env.ThreadID, env.Revision
	var voice bool
	if err = tx.QueryRowContext(ctx, `SELECT kind='voice' AND audience<>'direct' FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`, ch, space).Scan(&voice); err != nil {
		return out, err
	}
	if !voice {
		return out, ErrSpaceForbidden
	}
	readers, err := agentThreadReadersTx(ctx, tx, env.ThreadID)
	if err != nil {
		return out, err
	}
	out.Readers = len(readers)
	participants := make([]string, 0, len(v.Roster))
	for _, id := range readers {
		if v.Roster[id] != "" {
			participants = append(participants, id)
		}
	}
	if len(participants) != len(v.Roster) {
		return out, ErrSpaceForbidden
	}
	out.Participants = len(participants)
	digest := agentDigest(v.Roster)
	var current string
	err = tx.QueryRowContext(ctx, `SELECT digest,generation FROM voice_agent_rosters WHERE channel_id=$1 FOR UPDATE`, ch).Scan(&current, &out.Generation)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if v.Generation != "" && (current != digest || out.Generation != v.Generation) {
		return out, ErrAgentRequestStale
	}
	if current != digest {
		if _, err = tx.ExecContext(ctx, `DELETE FROM voice_agent_rosters WHERE channel_id=$1`, ch); err != nil {
			return out, err
		}
		out.Generation = uuid.NewString()
		if _, err = tx.ExecContext(ctx, `INSERT INTO voice_agent_rosters(channel_id,digest,generation) VALUES($1,$2,$3)`, ch, digest, out.Generation); err != nil {
			return out, err
		}
	}
	if consent != nil {
		if v.Generation == "" {
			return out, ErrAgentRequestStale
		}
		if *consent {
			_, err = tx.ExecContext(ctx, `INSERT INTO voice_agent_consents(generation,thread_id,user_id,purpose,revision,expires_at)
 VALUES($1,$2,$3,'notes',$4,now()+interval '5 minutes')
 ON CONFLICT(generation,thread_id,user_id,purpose) DO UPDATE SET revision=EXCLUDED.revision, expires_at=EXCLUDED.expires_at`,
				out.Generation, env.ThreadID, actor, env.Revision)
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM voice_agent_consents WHERE generation=$1 AND thread_id=$2 AND user_id=$3 AND purpose='notes'`, out.Generation, env.ThreadID, actor)
		}
		if err != nil {
			return out, err
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT count(*),coalesce(bool_or(user_id=$1),false) FROM voice_agent_consents WHERE generation=$2 AND thread_id=$3 AND revision=$4 AND user_id=ANY($5) AND purpose='notes' AND expires_at>clock_timestamp()`,
		actor, out.Generation, env.ThreadID, env.Revision, pq.Array(participants)).Scan(&out.Consented, &out.Mine)
	return out, err
}

func (db *Database) ReviewVoiceAddress(ctx context.Context, user string, v VoiceAddress, env AgentEnvironment, consent *bool) (VoiceReview, error) {
	var out VoiceReview
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = v.inspectTx(ctx, tx, user, env, consent)
		return err
	})
	return out, err
}

// Authorization and queue insertion share the transaction and roster lock.
// Only explicitly typed text is supported. No capture or screen grants.
func (v VoiceAddress) authorizeTx(ctx context.Context, tx *sql.Tx, user string, env AgentEnvironment) error {
	if v.Generation == "" {
		return ErrAgentRequestStale
	}
	review, err := v.inspectTx(ctx, tx, user, env, nil)
	if err != nil {
		return err
	}
	if !review.CanAddress || (v.Notes && review.Consented != review.Participants) {
		return ErrSpaceForbidden
	}
	if v.Notes {
		// One unanimous authorization grants one submission.
		_, err = tx.ExecContext(ctx, `DELETE FROM voice_agent_consents WHERE generation=$1 AND thread_id=$2 AND purpose='notes'`, v.Generation, env.ThreadID)
	}
	return err
}

type VoiceHost struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Only an opted-in background host can execute an enforced call turn.
// Ordinary Desktop presence can stay online without one.
func (db *Database) ReadyVoiceHosts(ctx context.Context, user, engine string) ([]VoiceHost, error) {
	hosts := []VoiceHost{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT d.device_id,d.name FROM account_devices d
 WHERE d.user_id=$1 AND d.remote_control AND d.platform IN ('macos','windows','linux')
 AND EXISTS(SELECT FROM device_presence p WHERE p.user_id=d.user_id AND p.device_id=d.device_id
 AND p.role='host' AND $2=ANY(p.ready_engines)) ORDER BY d.name,d.device_id`, user, engine)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h VoiceHost
			if err = rows.Scan(&h.ID, &h.Name); err != nil {
				return err
			}
			hosts = append(hosts, h)
		}
		return rows.Err()
	})
	return hosts, err
}
