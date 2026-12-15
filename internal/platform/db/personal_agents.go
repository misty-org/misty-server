package db

import (
	"context"
	"database/sql"
	"errors"
	"github.com/misty-org/misty-server/internal/platform/config"
	"strings"

	"github.com/google/uuid"
)

type PersonalAgent struct {
	Portrait     string `json:"portrait"`
	ID           string `json:"agent_id"`
	DomainID     string `json:"domain_id"`
	ThreadID     string `json:"thread_id"`
	Name         string `json:"agent_name"`
	Engine       string `json:"engine_id"`
	Revision     int64  `json:"revision"`
	Instructions string `json:"instructions"`
	CanRun       bool   `json:"can_run"`
}
type PersonalAgentInput struct {
	Portrait     string `json:"portrait"`
	Name         string `json:"name"`
	Engine       string `json:"engine_id"`
	Instructions string `json:"instructions"`
	Revision     int64  `json:"revision"`
}

func validPortrait(id string) bool { return id == "" || id == "scout" || id == "pip" }

func personalExecutionEnabled() bool { return config.Getenv("MISTY_PERSONAL_AGENTS") == "1" }
func personalChannel(id string) bool { return strings.HasPrefix(id, "personal_agent_") }

const personalAgentSelect = `SELECT a.id,a.domain_id,t.id,a.name,a.engine_id,a.revision,a.instructions,a.portrait
 FROM personal_agent_identities a
 JOIN security_domains d ON d.id=a.domain_id AND d.kind='personal' AND d.owner_user_id=a.owner_id
 JOIN space_agent_threads t ON t.personal_agent_id=a.id
 WHERE a.owner_id=$1`

func (db *Database) scanPersonalAgent(row interface{ Scan(...any) error }) (PersonalAgent, error) {
	var a PersonalAgent
	var sealed []byte
	err := row.Scan(&a.ID, &a.DomainID, &a.ThreadID, &a.Name, &a.Engine, &a.Revision, &sealed, &a.Portrait)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrSpaceNotFound
	}
	if err != nil {
		return a, err
	}
	raw, err := db.openAtRest("personal_agent_identities", "instructions", a.ID, sealed)
	a.Instructions = string(raw)
	a.CanRun = personalExecutionEnabled()
	return a, err
}
func (db *Database) PersonalAgents(ctx context.Context, user string) ([]PersonalAgent, error) {
	out := []PersonalAgent{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, personalAgentSelect+` ORDER BY a.created_at DESC,a.id`, user)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			a, err := db.scanPersonalAgent(rows)
			if err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) SavePersonalAgent(ctx context.Context, user, id string, in PersonalAgentInput) (PersonalAgent, error) {
	var a PersonalAgent
	if !personalExecutionEnabled() {
		return a, ErrSpaceForbidden
	}
	create := id == ""
	def, err := normalizeSpaceAgentDefinition(SpaceAgentDefinition{Name: in.Name, EngineID: in.Engine, Instructions: in.Instructions, Revision: in.Revision})
	if err != nil || !validPortrait(in.Portrait) || def.EngineID != "claude" || create != (in.Revision == 0) {
		return a, ErrSpaceInvalid
	}
	if create {
		id = "personal_agent_" + uuid.NewString()
	}
	sealed, err := db.sealAtRest("personal_agent_identities", "instructions", id, []byte(in.Instructions))
	if err != nil {
		return a, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		var domain string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM security_domains WHERE kind='personal' AND owner_user_id=$1 FOR UPDATE`, user).Scan(&domain); err != nil {
			return err
		}
		if create {
			if err := RequireAccountStorageRoomTx(ctx, tx, user, int64(len(sealed))); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO personal_agent_identities(id,domain_id,owner_id,name,instructions,engine_id,portrait) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, domain, user, def.Name, sealed, def.EngineID, in.Portrait); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_threads(id,space_id,channel_id,personal_agent_id,maker_user_id,main,open)
    VALUES($1,$2,$3,$3,$4,true,true)`, "agent_thread_"+uuid.NewString(), domain, id, user); err != nil {
				return err
			}
		} else {
			prior, err := db.scanPersonalAgent(tx.QueryRowContext(ctx, personalAgentSelect+` AND a.id=$2 FOR UPDATE OF t,a`, user, id))
			if err != nil {
				return err
			}
			if prior.Revision != in.Revision {
				return ErrSpaceConflict
			}
			if err = RequireAccountStorageRoomTx(ctx, tx, user, int64(len(in.Instructions)-len(prior.Instructions))); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE personal_agent_identities SET name=$2,instructions=$3,portrait=$4,revision=revision+1 WHERE id=$1`, id, def.Name, sealed, in.Portrait); err != nil {
				return err
			}
			if err = retireAgentRequestsTx(ctx, tx, prior.ThreadID, "revoked"); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM space_agent_leases WHERE thread_id=$1`, prior.ThreadID); err != nil {
				return err
			}
		}
		var err error
		a, err = db.scanPersonalAgent(tx.QueryRowContext(ctx, personalAgentSelect+` AND a.id=$2`, user, id))
		if err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, &agentChannel{spaceID: domain, conversationID: id}, user, "agent_thread.updated", a.ThreadID, map[string]any{"environment_revision": a.Revision})
	})
	return a, err
}

func personalChannelTx(ctx context.Context, tx *sql.Tx, user, domain, id string) (*agentChannel, error) {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM personal_agent_identities a JOIN security_domains d ON d.id=a.domain_id
 WHERE a.id=$1 AND a.domain_id=$2 AND a.owner_id=$3 AND d.kind='personal' AND d.owner_user_id=$3)`, id, domain, user).Scan(&ok); err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrSpaceNotFound
	}
	return &agentChannel{spaceID: domain, conversationID: id, canSend: personalExecutionEnabled(), pins: true}, nil
}

// This notification carries identifiers only. Clients re-fetch content from
// the authenticated thread service, including after a dropped notification.
func personalThreadEventTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, event, thread string, payload map[string]any) error {
	var user string
	err := tx.QueryRowContext(ctx, `SELECT owner_id FROM personal_agent_identities WHERE id=$1 AND domain_id=$2`, ch.conversationID, ch.spaceID).Scan(&user)
	if err != nil {
		return err
	}
	return notifySpaceControlTx(ctx, tx, map[string]any{"kind": "personal_agent_event", "user_ids": []string{user}, "event": map[string]any{"type": event, "space_id": ch.spaceID, "entity_id": thread, "payload": payload}})
}
