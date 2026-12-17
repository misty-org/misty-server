package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/misty-org/misty-server/internal/spaces"
)

const MaxSpaceExtensionBundleItems = 64

var (
	extBundleIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	extBundleCommitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
	extBundleHashPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type SpaceExtensionBundleItem struct {
	Source      string `json:"source"`
	ID          string `json:"id"`
	Version     string `json:"version"`
	Commit      string `json:"commit"`
	ContentHash string `json:"contentHash"`
	Reason      string `json:"reason"`
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func ValidateSpaceExtensionBundle(items []SpaceExtensionBundleItem) ([]SpaceExtensionBundleItem, error) {
	if len(items) > MaxSpaceExtensionBundleItems {
		return nil, ErrSpaceInvalid
	}
	out := make([]SpaceExtensionBundleItem, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		source := strings.TrimSpace(item.Source)
		if source != "catalog" && source != "git" {
			return nil, ErrSpaceInvalid
		}
		id := strings.TrimSpace(item.ID)
		if !extBundleIDPattern.MatchString(id) {
			return nil, ErrSpaceInvalid
		}
		version := strings.TrimSpace(item.Version)
		if version == "" || len(version) > 64 || hasControlChars(version) {
			return nil, ErrSpaceInvalid
		}
		commit := strings.TrimSpace(item.Commit)
		if !extBundleCommitPattern.MatchString(commit) {
			return nil, ErrSpaceInvalid
		}
		hash := strings.TrimSpace(item.ContentHash)
		if !extBundleHashPattern.MatchString(hash) {
			return nil, ErrSpaceInvalid
		}
		reason := strings.TrimSpace(item.Reason)
		if len(reason) > 240 || hasControlChars(reason) {
			return nil, ErrSpaceInvalid
		}
		key := source + ":" + id
		if _, dup := seen[key]; dup {
			return nil, ErrSpaceInvalid
		}
		seen[key] = struct{}{}
		out = append(out, SpaceExtensionBundleItem{
			Source:      source,
			ID:          id,
			Version:     version,
			Commit:      commit,
			ContentHash: hash,
			Reason:      reason,
		})
	}
	return out, nil
}

func (db *Database) SpaceExtensionBundle(ctx context.Context, userID, spaceID string) ([]SpaceExtensionBundleItem, error) {
	out := []SpaceExtensionBundleItem{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var raw []byte
		err := tx.QueryRowContext(ctx,
			`SELECT items FROM space_extension_bundles WHERE space_id=$1`, spaceID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return nil
		}
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

func (db *Database) SetSpaceExtensionBundle(
	ctx context.Context,
	userID, spaceID string,
	items []SpaceExtensionBundleItem,
) ([]SpaceExtensionBundleItem, error) {
	normalized, err := ValidateSpaceExtensionBundle(items)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, spaces.PermissionIntegrationsManage); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO space_extension_bundles (space_id, items, updated_by, updated_at)
			VALUES ($1, $2::jsonb, $3, now())
			ON CONFLICT (space_id) DO UPDATE
			SET items = EXCLUDED.items, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			spaceID, string(encoded), userID)
		return err
	})
	return normalized, err
}
