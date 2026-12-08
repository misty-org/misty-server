package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"

	"github.com/misty-org/misty-server/internal/seals"
)

const MaxMemorySealedBytes = 300000

var memoryNamePattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type MemoryFile struct {
	AgentID   string    `json:"agent_id"`
	Person    string    `json:"person"`
	Name      string    `json:"name"`
	Epoch     int64     `json:"epoch"`
	Sealed    []byte    `json:"sealed"`
	Version   int64     `json:"version"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

func requireMemoryScopeTx(ctx context.Context, tx *sql.Tx, actorID, projectID, agentID string) error {
	if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
		return err
	}
	if agentID == "" {
		return nil
	}
	_, err := projectAgentTx(ctx, tx, projectID, agentID)
	return err
}

func (db *Database) ProjectMemory(ctx context.Context, actorID, projectID, agentID string) ([]MemoryFile, error) {
	files := []MemoryFile{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireMemoryScopeTx(ctx, tx, actorID, projectID, agentID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT f.agent_id,f.person_user_id,f.name,f.epoch,f.sealed,f.version,f.updated_by,f.updated_at
			FROM project_memory f JOIN project_members m ON m.project_id=f.project_id AND m.user_id=f.person_user_id
			WHERE f.project_id=$1 AND f.agent_id=$2 ORDER BY f.person_user_id,f.name LIMIT 5000`, projectID, agentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var file MemoryFile
			if err := rows.Scan(&file.AgentID, &file.Person, &file.Name, &file.Epoch, &file.Sealed, &file.Version, &file.UpdatedBy, &file.UpdatedAt); err != nil {
				return err
			}
			files = append(files, file)
		}
		return rows.Err()
	})
	return files, err
}

func (db *Database) PutProjectMemory(ctx context.Context, actorID, projectID, agentID, person, name string, sealed []byte, baseVersion int64) (MemoryFile, error) {
	file := MemoryFile{AgentID: agentID, Person: person, Name: name, Sealed: sealed}
	if !memoryNamePattern.MatchString(name) || len(sealed) == 0 || len(sealed) > MaxMemorySealedBytes || baseVersion < 0 {
		return file, ErrSpaceInvalid
	}
	epoch, err := sealedMemoryEpoch(sealed)
	if err != nil {
		return file, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireMemoryScopeTx(ctx, tx, actorID, projectID, agentID); err != nil {
			return err
		}
		if _, err := projectRoleTx(ctx, tx, projectID, person); err != nil {
			return ErrSpaceInvalid
		}
		if err := requireWritableEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		var current int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM project_memory WHERE project_id=$1 AND agent_id=$2 AND person_user_id=$3 AND name=$4 FOR UPDATE`,
			projectID, agentID, person, name).Scan(&current)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if baseVersion != 0 {
				return ArtifactStaleError{}
			}
			err = tx.QueryRowContext(ctx, `INSERT INTO project_memory(project_id,agent_id,person_user_id,name,epoch,sealed,updated_by)
				VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING version,updated_at`, projectID, agentID, person, name, int64(epoch), sealed, actorID).
				Scan(&file.Version, &file.UpdatedAt)
		case err != nil:
			return err
		default:
			if current != baseVersion {
				return ArtifactStaleError{}
			}
			err = tx.QueryRowContext(ctx, `UPDATE project_memory SET epoch=$5,sealed=$6,version=version+1,updated_by=$7,updated_at=now()
				WHERE project_id=$1 AND agent_id=$2 AND person_user_id=$3 AND name=$4 RETURNING version,updated_at`,
				projectID, agentID, person, name, int64(epoch), sealed, actorID).Scan(&file.Version, &file.UpdatedAt)
		}
		file.Epoch, file.UpdatedBy = int64(epoch), actorID
		return err
	})
	return file, err
}

func (db *Database) DeleteProjectMemory(ctx context.Context, actorID, projectID, agentID, person, name string, baseVersion int64) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireMemoryScopeTx(ctx, tx, actorID, projectID, agentID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM project_memory WHERE project_id=$1 AND agent_id=$2 AND person_user_id=$3 AND name=$4 AND version=$5`,
			projectID, agentID, person, name, baseVersion)
		if err != nil {
			return err
		}
		if removed, _ := res.RowsAffected(); removed != 1 {
			return ArtifactStaleError{}
		}
		return nil
	})
}

func sealedMemoryEpoch(sealed []byte) (uint64, error) {
	epoch, ok := seals.BlobEpoch(sealed)
	if !ok {
		return 0, ErrSpaceInvalid
	}
	return epoch, nil
}
