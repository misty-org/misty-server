package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

type AgentInstallation struct {
	Portrait       string `json:"portrait"`
	ID             string `json:"installation_id"`
	PublicationID  string `json:"publication_id"`
	Revision       int64  `json:"revision"`
	SpaceID        string `json:"space_id"`
	SpaceName      string `json:"space_name"`
	ProjectID      string `json:"project_id"`
	Name           string `json:"name"`
	Instructions   string `json:"instructions"`
	Engine         string `json:"engine_id"`
	OwnerApproved  bool   `json:"owner_approved"`
	SpaceApproved  bool   `json:"space_approved"`
	State          string `json:"state"`
	AgentID        string `json:"agent_id"`
	CanApprove     bool   `json:"can_approve"`
	owner, manager string
}

type InstallAgentInput struct {
	PublicationID string `json:"publication_id"`
	Revision      int64  `json:"revision"`
	ProjectID     string `json:"project_id"`
	Approve       *bool  `json:"approve"`
}

func canInstallTx(ctx context.Context, tx *sql.Tx, user, space, project string) (bool, error) {
	access, err := memberAccessTx(ctx, tx, space, user)
	if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !canEditSpaceAgent(access) || !canMakeSpaceAgent(access) {
		return false, nil
	}
	if project != "" {
		m, err := projectMemberTx(ctx, tx, project, user)
		if errors.Is(err, ErrProjectNotFound) || errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if m.spaceID != space {
			return false, nil
		}
	}
	return true, nil
}

const installationSelect = `SELECT i.id,i.publication_id,p.revision,i.space_id,s.name,COALESCE(i.project_id,''),p.name,p.instructions,p.engine_id,
 i.owner_consent IS NOT NULL,i.space_consent IS NOT NULL,i.state,COALESCE(i.installed_id,''),a.owner_id,COALESCE(i.space_consent,''),p.portrait
 FROM agent_installations i JOIN agent_publications p ON p.id=i.publication_id
 JOIN personal_agent_identities a ON a.id=p.source_id JOIN spaces s ON s.id=i.space_id AND s.lifecycle_state='active'`

func (db *Database) scanInstallation(row interface{ Scan(...any) error }) (AgentInstallation, error) {
	var i AgentInstallation
	var sealed []byte
	err := row.Scan(&i.ID, &i.PublicationID, &i.Revision, &i.SpaceID, &i.SpaceName, &i.ProjectID, &i.Name, &sealed, &i.Engine, &i.OwnerApproved, &i.SpaceApproved, &i.State, &i.AgentID, &i.owner, &i.manager, &i.Portrait)
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrSpaceNotFound
	}
	if err != nil {
		return i, err
	}
	raw, err := db.openAtRest("agent_publications", "instructions", i.PublicationID, sealed)
	i.Instructions = string(raw)
	return i, err
}

func (db *Database) AgentInstallations(ctx context.Context, user, space string) ([]AgentInstallation, error) {
	out := []AgentInstallation{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if space != "" {
			allowed, err := canInstallTx(ctx, tx, user, space, "")
			if err != nil {
				return err
			}
			if !allowed {
				return ErrSpaceForbidden
			}
		}
		rows, err := tx.QueryContext(ctx, installationSelect+` WHERE ($2='' AND a.owner_id=$1) OR i.space_id=$2 ORDER BY i.created_at DESC`, user, space)
		if err != nil {
			return err
		}
		defer rows.Close()
		var all []AgentInstallation
		for rows.Next() {
			i, err := db.scanInstallation(rows)
			if err != nil {
				return err
			}
			all = append(all, i)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		for _, i := range all {
			manager, err := canInstallTx(ctx, tx, user, i.SpaceID, i.ProjectID)
			if err != nil {
				return err
			}
			if space != "" && !manager {
				continue
			}
			i.CanApprove = installationsEnabled() && i.State == "pending" && ((user == i.owner && !i.OwnerApproved) || (manager && !i.SpaceApproved))
			out = append(out, i)
		}
		return nil
	})
	return out, err
}

// The installed row is a new Space definition. Only the approval record
// points to the publication. Deleting its source cannot affect the copy.
func (db *Database) InstallAgent(ctx context.Context, user, space, id string, in InstallAgentInput) (AgentInstallation, error) {
	var out AgentInstallation
	if !installationsEnabled() {
		return out, ErrSpaceForbidden
	}
	create := id == ""
	if in.Revision < 1 || (create && (in.PublicationID == "" || in.Approve != nil)) || (!create && (in.Approve == nil || in.PublicationID != "" || in.ProjectID != "")) {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if create {
			p, err := db.scanPublication(tx.QueryRowContext(ctx, publicationSelect+` WHERE p.id=$1`, in.PublicationID))
			if err != nil {
				return err
			}
			if p.Revision != in.Revision {
				return ErrSpaceConflict
			}
			if _, err = memberAccessTx(ctx, tx, space, user); err != nil {
				return err
			}
			manager, err := canInstallTx(ctx, tx, user, space, in.ProjectID)
			if err != nil {
				return err
			}
			if !manager && p.owner != user {
				return ErrSpaceForbidden
			}
			if in.ProjectID != "" {
				m, err := projectMemberTx(ctx, tx, in.ProjectID, user)
				if err != nil {
					return hiddenAsNotFound(err)
				}
				if m.spaceID != space {
					return ErrSpaceNotFound
				}
			}
			id = "install_" + uuid.NewString()
			result, err := tx.ExecContext(ctx, `INSERT INTO agent_installations(id,publication_id,space_id,project_id) VALUES($1,$2,$3,NULLIF($4,'')) ON CONFLICT DO NOTHING`, id, in.PublicationID, space, in.ProjectID)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrSpaceConflict
			}
		}
		i, err := db.scanInstallation(tx.QueryRowContext(ctx, installationSelect+` WHERE i.id=$1 AND i.space_id=$2 FOR UPDATE OF i FOR SHARE OF p,a`, id, space))
		if err != nil {
			return err
		}
		manager, err := canInstallTx(ctx, tx, user, space, i.ProjectID)
		if err != nil {
			return err
		}
		if !manager && i.owner != user {
			return ErrSpaceForbidden
		}
		if i.Revision != in.Revision || i.State != "pending" {
			return ErrSpaceConflict
		}
		if !create && !*in.Approve {
			i.State = "declined"
		} else {
			if user == i.owner {
				i.OwnerApproved = true
			}
			if manager {
				i.SpaceApproved = true
				i.manager = user
			}
			if i.OwnerApproved && i.SpaceApproved {
				// Reauthorize both sides at the point of installation.
				allowed, err := canInstallTx(ctx, tx, i.manager, space, i.ProjectID)
				if err != nil {
					return err
				}
				if !allowed {
					i.SpaceApproved = false
					i.manager = ""
				} else {
					var avatar json.RawMessage
					if i.Portrait != "" {
						avatar, _ = json.Marshal(map[string]string{"portrait": i.Portrait})
					}
					def, err := normalizeSpaceAgentDefinition(SpaceAgentDefinition{Avatar: avatar, Name: i.Name, Instructions: i.Instructions, EngineID: i.Engine, ProjectID: i.ProjectID, Origin: "publication"})
					if err != nil {
						return err
					}
					i.AgentID = "agent_" + uuid.NewString()
					if err = putSpaceAgentTx(ctx, tx, i.manager, space, i.AgentID, def, &SpaceAgent{}); err != nil {
						return err
					}
					i.State = "installed"
				}
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_installations SET owner_consent=CASE WHEN $2 THEN $3 ELSE NULL END,space_consent=NULLIF($4,''),state=$5,installed_id=NULLIF($6,'') WHERE id=$1`, i.ID, i.OwnerApproved, i.owner, i.manager, i.State, i.AgentID)
		if err != nil {
			return err
		}
		out = i
		return nil
	})
	return out, err
}
