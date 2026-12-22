package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const (
	MaxWorkSyncItems       = 250
	MaxWorkSyncColumnBytes = 131072
)

var (
	ErrWorkSyncConflict = errors.New("work sync revision conflict")
	ErrWorkSyncInvalid  = errors.New("invalid work sync payload")
)

type WorkSyncSnapshot struct {
	Revision           int64           `json:"revision"`
	Workspaces         json.RawMessage `json:"workspaces"`
	Tabs               json.RawMessage `json:"tabs"`
	Bots               json.RawMessage `json:"bots"`
	Presets            json.RawMessage `json:"presets"`
	WorkspaceOverrides json.RawMessage `json:"workspace_overrides"`
	AutomationOwners   json.RawMessage `json:"automation_owners"`
	UpdatedAt          *time.Time      `json:"updated_at,omitempty"`
}

func emptyWorkSyncSnapshot() *WorkSyncSnapshot {
	return &WorkSyncSnapshot{
		Revision:           0,
		Workspaces:         json.RawMessage("[]"),
		Tabs:               json.RawMessage("[]"),
		Bots:               json.RawMessage("[]"),
		Presets:            json.RawMessage("[]"),
		WorkspaceOverrides: json.RawMessage("[]"),
		AutomationOwners:   json.RawMessage("[]"),
	}
}

func ValidateWorkSyncArray(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("[]"), nil
	}
	if len(trimmed) > MaxWorkSyncColumnBytes {
		return nil, ErrWorkSyncInvalid
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, ErrWorkSyncInvalid
	}
	if len(items) > MaxWorkSyncItems {
		return nil, ErrWorkSyncInvalid
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, ErrWorkSyncInvalid
	}
	if compact.Len() > MaxWorkSyncColumnBytes {
		return nil, ErrWorkSyncInvalid
	}
	return json.RawMessage(compact.Bytes()), nil
}

func scanWorkSyncRow(row *sql.Row) (*WorkSyncSnapshot, error) {
	var (
		rev                int64
		workspaces         []byte
		tabs               []byte
		bots               []byte
		presets            []byte
		workspaceOverrides []byte
		automationOwners   []byte
		updatedAt          time.Time
	)
	if err := row.Scan(
		&rev,
		&workspaces,
		&tabs,
		&bots,
		&presets,
		&workspaceOverrides,
		&automationOwners,
		&updatedAt,
	); err != nil {
		return nil, err
	}
	return &WorkSyncSnapshot{
		Revision:           rev,
		Workspaces:         json.RawMessage(workspaces),
		Tabs:               json.RawMessage(tabs),
		Bots:               json.RawMessage(bots),
		Presets:            json.RawMessage(presets),
		WorkspaceOverrides: json.RawMessage(workspaceOverrides),
		AutomationOwners:   json.RawMessage(automationOwners),
		UpdatedAt:          &updatedAt,
	}, nil
}

func selectWorkSyncTx(ctx context.Context, tx *sql.Tx, userID string) (*WorkSyncSnapshot, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT revision, workspaces, tabs, bots, presets, workspace_overrides, automation_owners, updated_at
		FROM user_work_sync
		WHERE user_id = $1
	`, userID)
	snap, err := scanWorkSyncRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return emptyWorkSyncSnapshot(), nil
	}
	return snap, err
}

func (db *Database) GetWorkSync(ctx context.Context, userID string) (*WorkSyncSnapshot, error) {
	var out *WorkSyncSnapshot
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var err error
		out, err = selectWorkSyncTx(ctx, tx, userID)
		return err
	})
	return out, err
}

type PutWorkSyncInput struct {
	ExpectedRevision   int64
	Workspaces         json.RawMessage
	Tabs               json.RawMessage
	Bots               json.RawMessage
	Presets            json.RawMessage
	WorkspaceOverrides json.RawMessage
	AutomationOwners   json.RawMessage
}

func (db *Database) PutWorkSync(
	ctx context.Context,
	userID string,
	expectedRevision int64,
	workspaces, tabs, bots json.RawMessage,
) (*WorkSyncSnapshot, error) {
	return db.PutWorkSyncV2(ctx, userID, PutWorkSyncInput{
		ExpectedRevision: expectedRevision,
		Workspaces:       workspaces,
		Tabs:             tabs,
		Bots:             bots,
	})
}

func (db *Database) PutWorkSyncV2(
	ctx context.Context,
	userID string,
	in PutWorkSyncInput,
) (*WorkSyncSnapshot, error) {
	if in.ExpectedRevision < 0 {
		return nil, ErrWorkSyncInvalid
	}
	validWorkspaces, err := ValidateWorkSyncArray(in.Workspaces)
	if err != nil {
		return nil, err
	}
	validTabs, err := ValidateWorkSyncArray(in.Tabs)
	if err != nil {
		return nil, err
	}
	validBots, err := ValidateWorkSyncArray(in.Bots)
	if err != nil {
		return nil, err
	}
	validPresets, err := ValidateWorkSyncArray(in.Presets)
	if err != nil {
		return nil, err
	}
	validWorkspaceOverrides, err := ValidateWorkSyncArray(in.WorkspaceOverrides)
	if err != nil {
		return nil, err
	}
	validAutomationOwners, err := ValidateWorkSyncArray(in.AutomationOwners)
	if err != nil {
		return nil, err
	}

	var out *WorkSyncSnapshot
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO user_work_sync (
					user_id, revision, workspaces, tabs, bots, presets, workspace_overrides, automation_owners
				)
				VALUES ($1, 1, $2::jsonb, $3::jsonb, $4::jsonb, $5::jsonb, $6::jsonb, $7::jsonb)
				ON CONFLICT (user_id) DO NOTHING
				RETURNING revision, workspaces, tabs, bots, presets, workspace_overrides, automation_owners, updated_at
			`, userID, []byte(validWorkspaces), []byte(validTabs), []byte(validBots),
				[]byte(validPresets), []byte(validWorkspaceOverrides), []byte(validAutomationOwners))
		} else {
			row = tx.QueryRowContext(ctx, `
				UPDATE user_work_sync
				SET revision = revision + 1,
					workspaces = $3::jsonb,
					tabs = $4::jsonb,
					bots = $5::jsonb,
					presets = $6::jsonb,
					workspace_overrides = $7::jsonb,
					automation_owners = $8::jsonb,
					updated_at = now()
				WHERE user_id = $1 AND revision = $2
				RETURNING revision, workspaces, tabs, bots, presets, workspace_overrides, automation_owners, updated_at
			`, userID, in.ExpectedRevision, []byte(validWorkspaces), []byte(validTabs), []byte(validBots),
				[]byte(validPresets), []byte(validWorkspaceOverrides), []byte(validAutomationOwners))
		}
		snap, scanErr := scanWorkSyncRow(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			current, curErr := selectWorkSyncTx(ctx, tx, userID)
			if curErr != nil {
				return curErr
			}
			out = current
			return ErrWorkSyncConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = snap
		return nil
	})
	return out, err
}
