package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
)

type OwnerBotCardVersion struct {
	ID               string          `json:"id"`
	OwnerUserID      string          `json:"owner_user_id"`
	BotID            string          `json:"bot_id"`
	CardVersion      int64           `json:"card_version"`
	CardJSON         json.RawMessage `json:"card_json"`
	CardSignature    string          `json:"card_signature,omitempty"`
	SignedByDeviceID string          `json:"signed_by_device_id,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
}

type RestoreOwnerBotCardInput struct {
	CardJSON         json.RawMessage
	CardSignature    string
	SignedByDeviceID string
}

func requireActiveSpaceMemberTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM space_members sm JOIN spaces s ON s.id = sm.space_id
		WHERE sm.user_id = $1 AND sm.space_id = $2 AND s.lifecycle_state = 'active'
	)`, userID, spaceID).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrOwnerSyncForbidden
	}
	return nil
}

func requireConfirmedDeviceTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return ErrDeviceNotConfirmed
	}
	var confirmed, revoked bool
	err := tx.QueryRowContext(ctx, `SELECT confirmed_at IS NOT NULL, revoked_at IS NOT NULL
		FROM account_devices WHERE user_id = $1 AND device_id = $2`, userID, deviceID).Scan(&confirmed, &revoked)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (revoked || !confirmed)) {
		return ErrDeviceNotConfirmed
	}
	return err
}

func confirmedDeviceUserPresentJKTTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) (string, error) {
	upJKT, _, err := confirmedDeviceKeysTx(ctx, tx, userID, deviceID)
	return upJKT, err
}

func confirmedDeviceKeysTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) (string, string, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return "", "", ErrDeviceNotConfirmed
	}
	var upJKT, bgJKT string
	var confirmed, revoked bool
	err := tx.QueryRowContext(ctx, `SELECT user_present_jkt, background_jkt, confirmed_at IS NOT NULL, revoked_at IS NOT NULL
		FROM account_devices WHERE user_id = $1 AND device_id = $2`, userID, deviceID).Scan(&upJKT, &bgJKT, &confirmed, &revoked)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (revoked || !confirmed || upJKT == "")) {
		return "", "", ErrDeviceNotConfirmed
	}
	return upJKT, bgJKT, err
}

func saveBotCardVersionTx(ctx context.Context, tx *sql.Tx, userID, botID string, version int64, cardJSON []byte, sig, signedByDeviceID string) error {
	id := "bcv_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO owner_bot_card_versions (id, owner_user_id, bot_id, card_version, card_json, card_signature, signed_by_device_id)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7)
	`, id, userID, botID, version, string(cardJSON), sig, signedByDeviceID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		DELETE FROM owner_bot_card_versions
		WHERE bot_id = $1 AND id NOT IN (
			SELECT id FROM owner_bot_card_versions
			WHERE bot_id = $1
			ORDER BY card_version DESC
			LIMIT $2
		)
	`, botID, maxBotCardVersionsHistory)
	return err
}

func (db *Database) ListOwnerBotCardVersions(ctx context.Context, userID, botID string) ([]OwnerBotCardVersion, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	out := []OwnerBotCardVersion{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM owner_bots WHERE id = $1`, botID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if owner != userID {
			return ErrOwnerSyncForbidden
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, owner_user_id, bot_id, card_version, card_json, card_signature, signed_by_device_id, created_at
			FROM owner_bot_card_versions
			WHERE owner_user_id = $1 AND bot_id = $2
			ORDER BY card_version DESC
			LIMIT $3
		`, userID, botID, maxBotCardVersionsHistory)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v OwnerBotCardVersion
			var raw []byte
			if err := rows.Scan(&v.ID, &v.OwnerUserID, &v.BotID, &v.CardVersion, &raw, &v.CardSignature, &v.SignedByDeviceID, &v.CreatedAt); err != nil {
				return err
			}
			v.CardJSON = json.RawMessage(raw)
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) RestoreOwnerBotCardVersion(ctx context.Context, userID, botID string, targetVersion int64, in RestoreOwnerBotCardInput) (*OwnerBot, error) {
	botID = strings.TrimSpace(botID)
	sig := strings.TrimSpace(in.CardSignature)
	signerDevice := strings.TrimSpace(in.SignedByDeviceID)
	if botID == "" || targetVersion < 1 {
		return nil, ErrOwnerSyncInvalid
	}
	if sig == "" {
		return nil, ErrCardSignatureRequired
	}
	var out *OwnerBot
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		cur, err := scanOwnerBot(tx.QueryRowContext(ctx, `SELECT `+ownerBotColumns+` FROM owner_bots WHERE id = $1 FOR UPDATE`, botID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if cur.OwnerUserID != userID || cur.ServerID != serverID {
			return ErrOwnerSyncForbidden
		}
		var targetRaw []byte
		err = tx.QueryRowContext(ctx, `
			SELECT card_json FROM owner_bot_card_versions
			WHERE owner_user_id = $1 AND bot_id = $2 AND card_version = $3
		`, userID, botID, targetVersion).Scan(&targetRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		cardBytes := targetRaw
		if len(bytes.TrimSpace(in.CardJSON)) > 0 {
			cardBytes, err = normalizeBotCardJSON(in.CardJSON)
			if err != nil {
				return err
			}
		}
		nextVersion := cur.CardVersion + 1
		mode, dailyMin, dailyUSD := cur.PermissionMode, cur.DailyMinutesLimit, cur.DailyUSDLimitCents
		var cardFields struct {
			PermissionMode     string `json:"permission_mode"`
			DailyMinutesLimit  *int   `json:"daily_minutes_limit"`
			DailyUSDLimitCents *int   `json:"daily_usd_limit_cents"`
		}
		if json.Unmarshal(cardBytes, &cardFields) == nil {
			if validBotPermissionMode(cardFields.PermissionMode) {
				mode = cardFields.PermissionMode
			}
			if cardFields.DailyMinutesLimit != nil && *cardFields.DailyMinutesLimit >= 1 && *cardFields.DailyMinutesLimit <= 1440 {
				dailyMin = *cardFields.DailyMinutesLimit
			}
			if cardFields.DailyUSDLimitCents != nil && *cardFields.DailyUSDLimitCents >= 0 && *cardFields.DailyUSDLimitCents <= 1000000 {
				dailyUSD = *cardFields.DailyUSDLimitCents
			}
		}
		raises := BotCardRaisesPower(cur, BotCardSnapshot{
			DefaultDeviceID: cur.DefaultDeviceID, PermissionMode: mode, DailyMinutesLimit: dailyMin, DailyUSDLimitCents: dailyUSD,
			CardJSON: cardBytes, RequiresReconfirm: false, Disabled: cur.DisabledAt != nil,
		})
		if err := verifyBotCardSignatureTx(ctx, tx, userID, signerDevice, sig, botID, cardBytes, nextVersion, !raises); err != nil {
			return err
		}
		updated, err := scanOwnerBot(tx.QueryRowContext(ctx, `
			UPDATE owner_bots
			SET permission_mode = $4, daily_minutes_limit = $5, daily_usd_limit_cents = $6,
				card_version = $7, card_json = $8::jsonb, card_signature = $9,
				signed_by_device_id = $10, signed_at = now(), requires_reconfirm = false,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3
			RETURNING `+ownerBotColumns,
			botID, userID, serverID, mode, dailyMin, dailyUSD, nextVersion, string(cardBytes), sig, signerDevice))
		if err != nil {
			return err
		}
		if err := saveBotCardVersionTx(ctx, tx, userID, botID, nextVersion, cardBytes, sig, signerDevice); err != nil {
			return err
		}
		if cur.RequiresReconfirm {
			if err := maybeClearGlobalBotReconfirmTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBot, ID: botID})
	})
	return out, err
}

func maybeClearGlobalBotReconfirmTx(ctx context.Context, tx *sql.Tx, userID string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE account_controls
		SET bots_require_reconfirm = false, bots_changed_at = now()
		WHERE user_id = $1 AND bots_require_reconfirm = true
		  AND NOT EXISTS (
			SELECT 1 FROM owner_bots
			WHERE owner_user_id = $1 AND archived_at IS NULL AND requires_reconfirm = true
		  )
	`, userID)
	return err
}

func resolveOwnerBotConflictTx(ctx context.Context, tx *sql.Tx, serverID, userID, id string) (*OwnerBot, error) {
	cur, curErr := scanOwnerBot(tx.QueryRowContext(ctx, `SELECT `+ownerBotColumns+` FROM owner_bots WHERE id = $1`, id))
	if errors.Is(curErr, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	if curErr != nil {
		return nil, curErr
	}
	if cur.OwnerUserID != userID || cur.ServerID != serverID {
		return nil, ErrOwnerSyncForbidden
	}
	return cur, ErrOwnerSyncConflict
}

// CanonicalBotCardPayload builds the sorted-key canonical JSON signed for DomainBotCard:
// {"bot_id":"<id>","card":<canonical_card_json>,"card_version":<int>}
func CanonicalBotCardPayload(botID string, cardJSON []byte, cardVersion int64) ([]byte, error) {
	trimmed := bytes.TrimSpace(cardJSON)
	if len(trimmed) == 0 {
		trimmed = []byte(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var parsedCard any
	if err := dec.Decode(&parsedCard); err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	return security.CanonicalJSONValue(map[string]any{
		"bot_id":       botID,
		"card":         parsedCard,
		"card_version": cardVersion,
	})
}

func verifyBotCardSignatureTx(ctx context.Context, tx *sql.Tx, userID, deviceID, sig, botID string, cardJSON []byte, expectedVersion int64, allowBackground bool) error {
	payload, err := CanonicalBotCardPayload(botID, cardJSON, expectedVersion)
	if err != nil {
		return ErrInvalidCardSignature
	}
	err = verifyOwnerRecordTx(ctx, tx, userID, deviceID, sig, security.DomainBotCard, payload, expectedVersion, allowBackground)
	if errors.Is(err, ErrInvalidSignature) {
		return ErrInvalidCardSignature
	}
	return err
}

// verifyOwnerRecordTx checks that one of the owner's confirmed devices signed this version of a record, with the key
// behind their fingerprint. allowBackground also takes the one the device uses by itself.
func verifyOwnerRecordTx(ctx context.Context, tx *sql.Tx, userID, deviceID, sig, domain string, payload []byte, version int64, allowBackground bool) error {
	upJKT, bgJKT, err := confirmedDeviceKeysTx(ctx, tx, userID, deviceID)
	if err != nil {
		return err
	}
	verified, err := security.VerifySignedRecord(sig, domain, payload, upJKT)
	if err != nil && allowBackground && security.ValidThumbprint(bgJKT) {
		verified, err = security.VerifySignedRecord(sig, domain, payload, bgJKT)
	}
	if err != nil || verified.Version != version {
		return ErrInvalidSignature
	}
	return nil
}
