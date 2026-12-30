package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) ListSpacePermissionHistory(
	ctx context.Context,
	userID, spaceID, page string,
	limit int,
) ([]SpacePermissionHistoryEntry, bool, error) {
	page = strings.TrimSpace(page)
	if page != "" && !isValidHistoryPage(page) {
		return nil, false, ErrSpaceInvalid
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	entries := []SpacePermissionHistoryEntry{}
	var canEdit bool
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		canEdit = canManageTeamEnv(access)
		var rows *sql.Rows
		if page != "" {
			rows, err = tx.QueryContext(ctx, `SELECT h.id, h.space_id, h.page, h.revision, h.rules, h.plain_policy, h.summary, COALESCE(h.updated_by,''), COALESCE(u.username,''), h.created_at
				FROM space_permission_document_history h LEFT JOIN users u ON u.id=h.updated_by
				WHERE h.space_id=$1 AND h.page=$2
				ORDER BY h.revision DESC, h.created_at DESC
				LIMIT $3`, spaceID, page, limit)
		} else {
			rows, err = tx.QueryContext(ctx, `SELECT h.id, h.space_id, h.page, h.revision, h.rules, h.plain_policy, h.summary, COALESCE(h.updated_by,''), COALESCE(u.username,''), h.created_at
				FROM space_permission_document_history h LEFT JOIN users u ON u.id=h.updated_by
				WHERE h.space_id=$1
				ORDER BY h.created_at DESC, h.revision DESC
				LIMIT $2`, spaceID, limit)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpacePermissionHistoryEntry
			var rulesRaw []byte
			var plainRaw []byte
			if err := rows.Scan(
				&item.ID, &item.SpaceID, &item.Page, &item.Revision,
				&rulesRaw, &plainRaw, &item.Summary,
				&item.UpdatedBy, &item.UpdatedByName, &item.CreatedAt,
			); err != nil {
				return err
			}
			item.Rules = json.RawMessage(rulesRaw)
			if len(plainRaw) > 0 {
				var parsed TeamPlainPolicy
				if err := json.Unmarshal(plainRaw, &parsed); err == nil {
					if parsed.AskFirst == nil {
						parsed.AskFirst = []string{}
					}
					if parsed.NeverAllow == nil {
						parsed.NeverAllow = []string{}
					}
					item.PlainPolicy = &parsed
				}
			}
			entries = append(entries, item)
		}
		return rows.Err()
	})
	return entries, canEdit, err
}

func (db *Database) RestoreSpacePermissionHistory(
	ctx context.Context,
	userID, spaceID, historyID, summary string,
) (*RestorePermissionHistoryResult, error) {
	historyID = strings.TrimSpace(historyID)
	if historyID == "" || len(historyID) > 128 {
		return nil, ErrSpaceInvalid
	}
	var out RestorePermissionHistoryResult
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		var targetPage string
		var targetRev int64
		var rulesRaw, plainRaw []byte
		err = tx.QueryRowContext(ctx, `SELECT page, revision, rules, plain_policy
			FROM space_permission_document_history
			WHERE id=$1 AND space_id=$2`, historyID, spaceID).Scan(&targetPage, &targetRev, &rulesRaw, &plainRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		restoreSummary, err := cleanSummary(summary, fmt.Sprintf("Restored revision #%d", targetRev))
		if err != nil {
			return err
		}
		out.Page = targetPage

		if targetPage == TeamPlainPolicyPage {
			if len(plainRaw) == 0 {
				return ErrSpaceInvalid
			}
			var parsed TeamPlainPolicy
			if err := json.Unmarshal(plainRaw, &parsed); err != nil {
				return ErrSpaceInvalid
			}
			normalized, err := normalizePlainPolicy(parsed)
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(normalized)
			if err != nil {
				return err
			}
			canonical, err := security.CanonicalJSON(encoded)
			if err != nil {
				return err
			}
			var nextRev int64
			err = tx.QueryRowContext(ctx, `INSERT INTO space_team_approval_policies(space_id, revision, plain_policy, summary, updated_by, updated_at)
				VALUES($1, 1, $2, $3, $4, now())
				ON CONFLICT(space_id) DO UPDATE SET
					revision = space_team_approval_policies.revision + 1,
					plain_policy = EXCLUDED.plain_policy,
					summary = EXCLUDED.summary,
					updated_by = EXCLUDED.updated_by,
					updated_at = now()
				RETURNING revision`, spaceID, string(canonical), restoreSummary, userID).Scan(&nextRev)
			if err != nil {
				return err
			}
			policy, err := approvalPolicyTx(ctx, tx, spaceID, true)
			if err != nil {
				return err
			}
			entry, err := recordPermissionDocumentHistoryTx(ctx, tx, spaceID, TeamPlainPolicyPage, nextRev, json.RawMessage(`{}`), &normalized, restoreSummary, userID)
			if err != nil {
				return err
			}
			out.Policy = &policy
			out.HistoryRow = entry
			_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, TeamPlainPolicyPage, map[string]any{
				"kind":          "approval_policy",
				"revision":      nextRev,
				"restored_from": targetRev,
			})
			return err
		}

		page, known := agentrules.FindPage(targetPage)
		if !known || !page.Space {
			return ErrSpaceInvalid
		}
		parsedRules, err := page.Parse(rulesRaw, false)
		if err != nil {
			return ErrSpaceInvalid
		}
		encoded, err := json.Marshal(parsedRules)
		if err != nil {
			return err
		}
		canonical, err := security.CanonicalJSON(encoded)
		if err != nil {
			return err
		}
		var nextRev int64
		err = tx.QueryRowContext(ctx, `INSERT INTO space_permission_documents(space_id, page, revision, rules, updated_by, updated_at)
			VALUES($1, $2, 1, $3, $4, now())
			ON CONFLICT(space_id, page) DO UPDATE SET
				revision = space_permission_documents.revision + 1,
				rules = EXCLUDED.rules,
				updated_by = EXCLUDED.updated_by,
				updated_at = now()
			RETURNING revision`, spaceID, page.ID, string(canonical), userID).Scan(&nextRev)
		if err != nil {
			return err
		}
		space, err := documentSpaceTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		doc, err := shownDocumentTx(ctx, tx, access, space, page)
		if err != nil {
			return err
		}
		entry, err := recordPermissionDocumentHistoryTx(ctx, tx, spaceID, page.ID, nextRev, canonical, nil, restoreSummary, userID)
		if err != nil {
			return err
		}
		out.Document = doc
		out.HistoryRow = entry
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, PermissionsEvent, page.ID, map[string]any{
			"page":          page.ID,
			"revision":      nextRev,
			"restored_from": targetRev,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
