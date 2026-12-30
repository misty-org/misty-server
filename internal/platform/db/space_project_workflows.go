package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// SpaceProjectWorkflow holds a sanitized workflow definition (blocks/edges/variables) shared
// with members who can see a Space Project. Secrets, accounts, schedules, and runs never sync.
type SpaceProjectWorkflow struct {
	ID              string          `json:"id"`
	SpaceID         string          `json:"space_id"`
	ProjectID       string          `json:"project_id"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	DefinitionJSON  json.RawMessage `json:"definition_json"`
	Revision        int64           `json:"revision"`
	CreatedByUserID string          `json:"created_by_user_id,omitempty"`
	UpdatedByUserID string          `json:"updated_by_user_id,omitempty"`
	CanManage       bool            `json:"can_manage"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type SpaceProjectWorkflowInput struct {
	Name           *string          `json:"name"`
	Description    *string          `json:"description"`
	DefinitionJSON *json.RawMessage `json:"definition_json"`
	Revision       int64            `json:"revision"`
}

const (
	maxProjectWorkflows     = 100
	maxProjectWorkflowBytes = 512 * 1024
	projectWorkflowColumns  = `w.id,w.space_id,w.project_id,w.name,w.description,w.definition_json,w.revision,COALESCE(w.created_by_user_id,''),COALESCE(w.updated_by_user_id,''),w.created_at,w.updated_at`
)

// forbiddenWorkflowKeys blocks secret values or raw credentials from ever being stored in a
// shared workflow definition; workflows reference secrets by {{NAME}} and bind accounts locally.
var forbiddenWorkflowKeys = map[string]bool{
	"secret_value":  true,
	"secretvalue":   true,
	"access_token":  true,
	"accesstoken":   true,
	"refresh_token": true,
	"refreshtoken":  true,
	"api_key":       true,
	"apikey":        true,
	"app_token":     true,
	"apptoken":      true,
	"password":      true,
	"private_key":   true,
	"privatekey":    true,
}

func containsForbiddenWorkflowKey(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			if forbiddenWorkflowKeys[strings.ToLower(strings.TrimSpace(key))] {
				if str, ok := nested.(string); !ok || strings.TrimSpace(str) != "" {
					return true
				}
			}
			if containsForbiddenWorkflowKey(nested) {
				return true
			}
		}
	case []any:
		for _, item := range typed {
			if containsForbiddenWorkflowKey(item) {
				return true
			}
		}
	}
	return false
}

func validateWorkflowDefinition(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return json.RawMessage(`{}`), nil
	}
	if len(trimmed) > maxProjectWorkflowBytes {
		return nil, ErrSpaceInvalid
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil || parsed == nil {
		return nil, ErrSpaceInvalid
	}
	if containsForbiddenWorkflowKey(parsed) {
		return nil, ErrSpaceInvalid
	}
	return json.RawMessage(trimmed), nil
}

func scanProjectWorkflow(row interface{ Scan(...any) error }, access *memberAccess, userID string) (*SpaceProjectWorkflow, error) {
	out := &SpaceProjectWorkflow{}
	var def []byte
	if err := row.Scan(&out.ID, &out.SpaceID, &out.ProjectID, &out.Name, &out.Description, &def, &out.Revision, &out.CreatedByUserID, &out.UpdatedByUserID, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return nil, err
	}
	if len(def) == 0 {
		out.DefinitionJSON = json.RawMessage(`{}`)
	} else {
		out.DefinitionJSON = json.RawMessage(def)
	}
	out.CanManage = canManageTaskContent(access, out.CreatedByUserID, userID)
	return out, nil
}

func (db *Database) SpaceProjectWorkflows(ctx context.Context, userID, spaceID, projectID string) ([]SpaceProjectWorkflow, error) {
	items := []SpaceProjectWorkflow{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+projectWorkflowColumns+` FROM space_project_workflows w
			WHERE w.space_id=$1 AND w.project_id=$2 ORDER BY w.updated_at DESC, w.id LIMIT $3`, spaceID, projectID, maxProjectWorkflows)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanProjectWorkflow(rows, access, userID)
			if err != nil {
				return err
			}
			items = append(items, *item)
		}
		return cmp.Or(rows.Err(), rows.Close())
	})
	return items, err
}

func (db *Database) SpaceProjectWorkflow(ctx context.Context, userID, spaceID, projectID, workflowID string) (*SpaceProjectWorkflow, error) {
	var out *SpaceProjectWorkflow
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		var scanErr error
		out, scanErr = scanProjectWorkflow(tx.QueryRowContext(ctx, `SELECT `+projectWorkflowColumns+` FROM space_project_workflows w
			WHERE w.space_id=$1 AND w.project_id=$2 AND w.id=$3`, spaceID, projectID, workflowID), access, userID)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return scanErr
	})
	return out, err
}

func (db *Database) CreateSpaceProjectWorkflow(ctx context.Context, userID, spaceID, projectID string, input SpaceProjectWorkflowInput) (*SpaceProjectWorkflow, error) {
	if input.Name == nil {
		return nil, ErrSpaceInvalid
	}
	name, err := cleanName(*input.Name, 120)
	if err != nil {
		return nil, err
	}
	description := ""
	if input.Description != nil {
		description = strings.TrimSpace(*input.Description)
		if utf8.RuneCountInString(description) > 2000 {
			return nil, ErrSpaceInvalid
		}
	}
	var def json.RawMessage
	if input.DefinitionJSON != nil {
		def, err = validateWorkflowDefinition(*input.DefinitionJSON)
	} else {
		def = json.RawMessage(`{}`)
	}
	if err != nil {
		return nil, err
	}

	var out *SpaceProjectWorkflow
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-project-workflows:"+projectID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_project_workflows WHERE project_id=$1`, projectID).Scan(&count); err != nil {
			return err
		}
		if count >= maxProjectWorkflows {
			return ErrSpaceLimit
		}
		id := "pwf_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_workflows(id,space_id,project_id,name,description,definition_json,created_by_user_id,updated_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$7)`, id, spaceID, projectID, name, description, []byte(def), userID); err != nil {
			return err
		}
		out, err = scanProjectWorkflow(tx.QueryRowContext(ctx, `SELECT `+projectWorkflowColumns+` FROM space_project_workflows w WHERE w.id=$1`, id), access, userID)
		if err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.workflow.created", id, map[string]any{"project_id": projectID, "workflow_id": id})
		return err
	})
	return out, err
}

func (db *Database) UpdateSpaceProjectWorkflow(ctx context.Context, userID, spaceID, projectID, workflowID string, input SpaceProjectWorkflowInput) (*SpaceProjectWorkflow, error) {
	var out *SpaceProjectWorkflow
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM space_project_workflows WHERE space_id=$1 AND project_id=$2 AND id=$3 FOR UPDATE`, spaceID, projectID, workflowID).Scan(&revision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if input.Revision != 0 && input.Revision != revision {
			return ErrSpaceConflict
		}
		if input.Name != nil {
			name, err := cleanName(*input.Name, 120)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_workflows SET name=$2 WHERE id=$1`, workflowID, name); err != nil {
				return err
			}
		}
		if input.Description != nil {
			description := strings.TrimSpace(*input.Description)
			if utf8.RuneCountInString(description) > 2000 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_workflows SET description=$2 WHERE id=$1`, workflowID, description); err != nil {
				return err
			}
		}
		if input.DefinitionJSON != nil {
			def, err := validateWorkflowDefinition(*input.DefinitionJSON)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_workflows SET definition_json=$2 WHERE id=$1`, workflowID, []byte(def)); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_project_workflows SET revision=revision+1,updated_by_user_id=$2,updated_at=now() WHERE id=$1`, workflowID, userID); err != nil {
			return err
		}
		out, err = scanProjectWorkflow(tx.QueryRowContext(ctx, `SELECT `+projectWorkflowColumns+` FROM space_project_workflows w WHERE w.id=$1`, workflowID), access, userID)
		if err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.workflow.updated", workflowID, map[string]any{"project_id": projectID, "workflow_id": workflowID})
		return err
	})
	return out, err
}

func (db *Database) DeleteSpaceProjectWorkflow(ctx context.Context, userID, spaceID, projectID, workflowID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		existing, err := scanProjectWorkflow(tx.QueryRowContext(ctx, `SELECT `+projectWorkflowColumns+` FROM space_project_workflows w
			WHERE w.space_id=$1 AND w.project_id=$2 AND w.id=$3`, spaceID, projectID, workflowID), access, userID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		project, err := projectTx(ctx, tx, access, userID, spaceID, projectID)
		if err != nil {
			return err
		}
		if !existing.CanManage && !project.CanManage {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_workflows WHERE id=$1`, workflowID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.workflow.removed", workflowID, map[string]any{"project_id": projectID, "workflow_id": workflowID})
		return err
	})
}
