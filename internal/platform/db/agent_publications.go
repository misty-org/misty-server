package db

import (
	"context"
	"database/sql"
	"errors"
	"github.com/misty-org/misty-server/internal/platform/config"

	"github.com/google/uuid"
)

type AgentPublication struct {
	Portrait     string `json:"portrait"`
	ID           string `json:"publication_id"`
	AgentID      string `json:"agent_id"`
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
	Engine       string `json:"engine_id"`
	Revision     int64  `json:"revision"`
	owner        string
}

type PublishAgentInput struct {
	Portrait     string `json:"portrait"`
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
	Revision     int64  `json:"revision"`
}

func installationsEnabled() bool { return config.Getenv("MISTY_AGENT_INSTALLATIONS") == "1" }

// Publication is an immutable, separately sealed copy of reviewed text.
// Nothing is implicitly copied from private instructions, tools or memory.
func (db *Database) PublishAgent(ctx context.Context, user, agent string, in PublishAgentInput) (AgentPublication, error) {
	var p AgentPublication
	if !validPortrait(in.Portrait) {
		return p, ErrSpaceInvalid
	}
	if !installationsEnabled() {
		return p, ErrSpaceForbidden
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		a, err := db.scanPersonalAgent(tx.QueryRowContext(ctx, personalAgentSelect+` AND a.id=$2 FOR SHARE OF a`, user, agent))
		if err != nil {
			return err
		}
		if a.Revision != in.Revision {
			return ErrSpaceConflict
		}
		def, err := normalizeSpaceAgentDefinition(SpaceAgentDefinition{Name: in.Name, Instructions: in.Instructions, EngineID: a.Engine})
		if err != nil {
			return err
		}
		p = AgentPublication{ID: "publication_" + uuid.NewString(), AgentID: a.ID, Revision: a.Revision, Name: def.Name, Instructions: def.Instructions, Engine: def.EngineID, Portrait: in.Portrait, owner: user}
		sealed, err := db.sealAtRest("agent_publications", "instructions", p.ID, []byte(p.Instructions))
		if err != nil {
			return err
		}
		if err = RequireAccountStorageRoomTx(ctx, tx, user, int64(len(sealed))); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_publications(id,source_id,revision,name,instructions,engine_id,portrait)
     VALUES($1,$2,$3,$4,$5,$6,$7)`, p.ID, p.AgentID, p.Revision, p.Name, sealed, p.Engine, p.Portrait)
		return err
	})
	return p, err
}

const publicationSelect = `SELECT p.id,p.source_id,p.name,p.instructions,p.engine_id,p.revision,a.owner_id,p.portrait
 FROM agent_publications p JOIN personal_agent_identities a ON a.id=p.source_id`

func (db *Database) scanPublication(row interface{ Scan(...any) error }) (AgentPublication, error) {
	var p AgentPublication
	var sealed []byte
	err := row.Scan(&p.ID, &p.AgentID, &p.Name, &sealed, &p.Engine, &p.Revision, &p.owner, &p.Portrait)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrSpaceNotFound
	}
	if err != nil {
		return p, err
	}
	raw, err := db.openAtRest("agent_publications", "instructions", p.ID, sealed)
	p.Instructions = string(raw)
	return p, err
}

func (db *Database) AgentPublications(ctx context.Context, user, id string) ([]AgentPublication, error) {
	out := []AgentPublication{}
	if user == "" {
		return nil, ErrSpaceForbidden
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, publicationSelect+` WHERE (a.owner_id=$1 AND $2='') OR (p.id=$2 AND $2<>'') ORDER BY p.created_at DESC`, user, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := db.scanPublication(rows)
			if err != nil {
				return err
			}
			if user != p.owner {
				p.AgentID = ""
			}
			out = append(out, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if id != "" && len(out) != 1 {
			return ErrSpaceNotFound
		}
		return nil
	})
	return out, err
}
