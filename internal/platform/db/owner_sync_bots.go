package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	ErrSpaceRequired         = errors.New("at least one active space is required before creating a bot")
	ErrCardSignatureRequired = errors.New("signed bot card from a confirmed device is required")
	ErrInvalidCardSignature  = errors.New("invalid bot card signature")
	ErrInvalidSignature      = errors.New("the owner's device didn't sign this")
	ErrDeviceNotConfirmed    = errors.New("device is not confirmed")
	ErrBotRequiresReconfirm  = errors.New("bot requires re-confirmation before running")
	ErrBotDisabled           = errors.New("bot is disabled")
	ErrLeadExists            = errors.New("the owner already has a lead bot")
)

type OwnerBot struct {
	ID                 string          `json:"id"`
	ServerID           string          `json:"server_id"`
	OwnerUserID        string          `json:"owner_user_id"`
	DefaultDeviceID    string          `json:"default_device_id,omitempty"`
	UsualSpaceID       string          `json:"usual_space_id,omitempty"`
	Name               string          `json:"name"`
	Avatar             string          `json:"avatar"`
	ThreadID           string          `json:"thread_id"`
	Provider           string          `json:"provider"`
	Model              string          `json:"model"`
	Instructions       string          `json:"instructions"`
	PermissionMode     string          `json:"permission_mode"`
	DailyMinutesLimit  int             `json:"daily_minutes_limit"`
	DailyUSDLimitCents int             `json:"daily_usd_limit_cents"`
	CardVersion        int64           `json:"card_version"`
	CardJSON           json.RawMessage `json:"card_json"`
	CardSignature      string          `json:"card_signature,omitempty"`
	SignedByDeviceID   string          `json:"signed_by_device_id,omitempty"`
	SignedAt           *time.Time      `json:"signed_at,omitempty"`
	RequiresReconfirm  bool            `json:"requires_reconfirm"`
	IsLead             bool            `json:"is_lead"`
	DisabledAt         *time.Time      `json:"disabled_at,omitempty"`
	Revision           int64           `json:"revision"`
	ArchivedAt         *time.Time      `json:"archived_at,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

type PutOwnerBotInput struct {
	ID                 string
	DefaultDeviceID    string
	UsualSpaceID       string
	Name               string
	Avatar             string
	ThreadID           string
	Provider           string
	Model              string
	Instructions       string
	PermissionMode     string
	DailyMinutesLimit  *int
	DailyUSDLimitCents *int
	CardVersion        int64
	CardJSON           json.RawMessage
	CardSignature      string
	SignedByDeviceID   string
	CallerDeviceID     string
	RequiresReconfirm  *bool
	Disabled           *bool
	IsLead             *bool
	ExpectedRevision   int64
	Archived           *bool
}

const (
	// AccountTopicBot says that one of the owner's Bots changed. Its ID is the Bot's.
	AccountTopicBot = "bot"

	maxOwnerBotInstructions   = 32 << 10
	maxOwnerBotCardBytes      = 32 << 10
	defaultBotDailyMinutes    = 60
	defaultBotDailyUSDCents   = 500
	maxBotCardVersionsHistory = 20

	ownerBotColumns = `id, server_id, owner_user_id, COALESCE(default_device_id,''), COALESCE(usual_space_id,''),
		name, avatar, thread_id, provider, model, instructions, permission_mode, daily_minutes_limit,
		daily_usd_limit_cents, card_version, card_json, card_signature, signed_by_device_id, signed_at,
		requires_reconfirm, disabled_at, revision, archived_at, created_at, updated_at, is_lead`
)

func scanOwnerBot(scanner interface{ Scan(...any) error }) (*OwnerBot, error) {
	var (
		b          OwnerBot
		cardRaw    []byte
		signedAt   sql.NullTime
		disabledAt sql.NullTime
		archivedAt sql.NullTime
	)
	if err := scanner.Scan(
		&b.ID, &b.ServerID, &b.OwnerUserID, &b.DefaultDeviceID, &b.UsualSpaceID,
		&b.Name, &b.Avatar, &b.ThreadID, &b.Provider, &b.Model, &b.Instructions,
		&b.PermissionMode, &b.DailyMinutesLimit, &b.DailyUSDLimitCents,
		&b.CardVersion, &cardRaw, &b.CardSignature, &b.SignedByDeviceID, &signedAt,
		&b.RequiresReconfirm, &disabledAt, &b.Revision, &archivedAt, &b.CreatedAt, &b.UpdatedAt, &b.IsLead,
	); err != nil {
		return nil, err
	}
	if len(cardRaw) == 0 {
		cardRaw = []byte(`{}`)
	}
	b.CardJSON = json.RawMessage(cardRaw)
	if signedAt.Valid {
		t := signedAt.Time
		b.SignedAt = &t
	}
	if disabledAt.Valid {
		t := disabledAt.Time
		b.DisabledAt = &t
	}
	if archivedAt.Valid {
		t := archivedAt.Time
		b.ArchivedAt = &t
	}
	return &b, nil
}

func (db *Database) ListOwnerBots(ctx context.Context, userID string) ([]OwnerBot, error) {
	out := []OwnerBot{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT `+ownerBotColumns+`
			FROM owner_bots
			WHERE owner_user_id = $1 AND server_id = $2
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanOwnerBot(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

func normalizeBotCardJSON(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte(`{}`), nil
	}
	if len(trimmed) > maxOwnerBotCardBytes || !bytes.HasPrefix(trimmed, []byte("{")) || !json.Valid(trimmed) {
		return nil, ErrOwnerSyncInvalid
	}
	return trimmed, nil
}

func validBotPermissionMode(mode string) bool {
	return mode == "ask" || mode == "approved_ahead" || mode == "bypass"
}

func (db *Database) UpsertOwnerBot(ctx context.Context, userID string, in PutOwnerBotInput) (*OwnerBot, error) {
	id := strings.TrimSpace(in.ID)
	defaultDevice := strings.TrimSpace(in.DefaultDeviceID)
	usualSpace := strings.TrimSpace(in.UsualSpaceID)
	name := strings.TrimSpace(in.Name)
	threadID := strings.TrimSpace(in.ThreadID)
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	model := strings.TrimSpace(in.Model)
	instructions := strings.TrimSpace(in.Instructions)
	if id == "" || len(id) > 128 || len(defaultDevice) > 128 || len(usualSpace) > 128 ||
		name == "" || len(name) > 256 || threadID == "" || len(threadID) > 128 || in.ExpectedRevision < 0 ||
		provider == "" || len(provider) > 64 || len(model) > 256 || len(instructions) > maxOwnerBotInstructions ||
		len(in.CardSignature) > 8192 {
		return nil, ErrOwnerSyncInvalid
	}
	if in.PermissionMode != "" && !validBotPermissionMode(in.PermissionMode) {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBot
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if usualSpace != "" {
			if err := requireActiveSpaceMemberTx(ctx, tx, userID, usualSpace); err != nil {
				return err
			}
		}
		if in.ExpectedRevision == 0 {
			bot, err := createOwnerBotTx(ctx, tx, serverID, userID, in, defaultDevice, usualSpace, name, threadID, provider, model, instructions)
			if err != nil {
				out = bot
				return err
			}
			out = bot
			return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBot, ID: id})
		}
		bot, err := updateOwnerBotTx(ctx, tx, serverID, userID, in, defaultDevice, usualSpace, name, threadID, provider, model, instructions)
		if err != nil {
			out = bot
			return err
		}
		out = bot
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBot, ID: id})
	})
	return out, err
}

func createOwnerBotTx(ctx context.Context, tx *sql.Tx, serverID, userID string, in PutOwnerBotInput,
	defaultDevice, usualSpace, name, threadID, provider, model, instructions string) (*OwnerBot, error) {
	var hasSpace bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM space_members sm JOIN spaces s ON s.id = sm.space_id
		WHERE sm.user_id = $1 AND s.lifecycle_state = 'active')`, userID).Scan(&hasSpace); err != nil {
		return nil, err
	}
	if !hasSpace {
		return nil, ErrSpaceRequired
	}
	mode := in.PermissionMode
	if mode == "" {
		mode = "ask"
	}
	dailyMin := defaultBotDailyMinutes
	if in.DailyMinutesLimit != nil {
		dailyMin = *in.DailyMinutesLimit
	}
	dailyUSD := defaultBotDailyUSDCents
	if in.DailyUSDLimitCents != nil {
		dailyUSD = *in.DailyUSDLimitCents
	}
	if dailyMin < 1 || dailyMin > 1440 || dailyUSD < 0 || dailyUSD > 1000000 {
		return nil, ErrOwnerSyncInvalid
	}
	cardVersion := in.CardVersion
	if cardVersion == 0 {
		cardVersion = 1
	}
	if cardVersion < 1 {
		return nil, ErrOwnerSyncInvalid
	}
	cardBytes, err := normalizeBotCardJSON(in.CardJSON)
	if err != nil {
		return nil, err
	}
	raises := BotCardRaisesPower(nil, BotCardSnapshot{
		DefaultDeviceID: defaultDevice, PermissionMode: mode, DailyMinutesLimit: dailyMin, DailyUSDLimitCents: dailyUSD, CardJSON: cardBytes,
	})
	sig := strings.TrimSpace(in.CardSignature)
	signerDevice := strings.TrimSpace(in.SignedByDeviceID)
	if signerDevice == "" {
		signerDevice = strings.TrimSpace(in.CallerDeviceID)
	}
	if sig == "" {
		return nil, ErrCardSignatureRequired
	}
	if err := verifyBotCardSignatureTx(ctx, tx, userID, signerDevice, sig, strings.TrimSpace(in.ID), cardBytes, cardVersion, !raises); err != nil {
		return nil, err
	}
	var archivedArg, disabledArg any
	if in.Archived != nil && *in.Archived {
		archivedArg = time.Now().UTC()
	}
	if in.Disabled != nil && *in.Disabled {
		disabledArg = time.Now().UTC()
	}
	requiresReconfirm := in.RequiresReconfirm != nil && *in.RequiresReconfirm
	row := tx.QueryRowContext(ctx, `
		INSERT INTO owner_bots (
			id, server_id, owner_user_id, default_device_id, usual_space_id,
			name, avatar, thread_id, provider, model, instructions,
			permission_mode, daily_minutes_limit, daily_usd_limit_cents,
			card_version, card_json, card_signature, signed_by_device_id, signed_at,
			requires_reconfirm, disabled_at, revision, archived_at, is_lead
		) VALUES (
			$1, $2, $3, NULLIF($4,''), NULLIF($5,''),
			$6, $7, $8, $9, $10, $11,
			$12, $13, $14,
			$15, $16::jsonb, $17, $18, now(),
			$19, $20, 1, $21, $22
		) ON CONFLICT (id) DO NOTHING
		RETURNING `+ownerBotColumns,
		strings.TrimSpace(in.ID), serverID, userID, defaultDevice, usualSpace,
		name, in.Avatar, threadID, provider, model, instructions,
		mode, dailyMin, dailyUSD,
		cardVersion, string(cardBytes), sig, signerDevice,
		requiresReconfirm, disabledArg, archivedArg, in.IsLead != nil && *in.IsLead)
	b, scanErr := scanOwnerBot(row)
	if errors.Is(scanErr, sql.ErrNoRows) {
		return resolveOwnerBotConflictTx(ctx, tx, serverID, userID, strings.TrimSpace(in.ID))
	}
	if isUniqueViolation(scanErr) {
		return nil, ErrLeadExists
	}
	if scanErr != nil {
		return nil, scanErr
	}
	if err := saveBotCardVersionTx(ctx, tx, userID, b.ID, b.CardVersion, cardBytes, sig, signerDevice); err != nil {
		return nil, err
	}
	if err := ensureBotConversationTx(ctx, tx, userID, b.ID, b.ThreadID, ""); err != nil {
		return nil, err
	}
	return b, tellBotConversationTx(ctx, tx, userID, b.ThreadID)
}

func updateOwnerBotTx(ctx context.Context, tx *sql.Tx, serverID, userID string, in PutOwnerBotInput,
	defaultDevice, usualSpace, name, threadID, provider, model, instructions string) (*OwnerBot, error) {
	id := strings.TrimSpace(in.ID)
	cur, err := scanOwnerBot(tx.QueryRowContext(ctx, `SELECT `+ownerBotColumns+` FROM owner_bots WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	if err != nil {
		return nil, err
	}
	if cur.OwnerUserID != userID || cur.ServerID != serverID {
		return nil, ErrOwnerSyncForbidden
	}
	if cur.Revision != in.ExpectedRevision {
		return cur, ErrOwnerSyncConflict
	}
	mode := cur.PermissionMode
	if in.PermissionMode != "" {
		mode = in.PermissionMode
	}
	dailyMin := cur.DailyMinutesLimit
	if in.DailyMinutesLimit != nil {
		dailyMin = *in.DailyMinutesLimit
	}
	dailyUSD := cur.DailyUSDLimitCents
	if in.DailyUSDLimitCents != nil {
		dailyUSD = *in.DailyUSDLimitCents
	}
	if dailyMin < 1 || dailyMin > 1440 || dailyUSD < 0 || dailyUSD > 1000000 {
		return nil, ErrOwnerSyncInvalid
	}
	cardBytes := cur.CardJSON
	if len(bytes.TrimSpace(in.CardJSON)) > 0 {
		cardBytes, err = normalizeBotCardJSON(in.CardJSON)
		if err != nil {
			return nil, err
		}
	}
	nextVersion := cur.CardVersion + 1
	if in.CardVersion != 0 {
		if in.CardVersion <= cur.CardVersion {
			return cur, ErrOwnerSyncConflict
		}
		nextVersion = in.CardVersion
	}
	nextReconfirm := cur.RequiresReconfirm
	if in.RequiresReconfirm != nil {
		nextReconfirm = *in.RequiresReconfirm
	}
	nextDisabled := cur.DisabledAt != nil
	if in.Disabled != nil {
		nextDisabled = *in.Disabled
	}
	raises := BotCardRaisesPower(cur, BotCardSnapshot{
		DefaultDeviceID: defaultDevice, PermissionMode: mode, DailyMinutesLimit: dailyMin, DailyUSDLimitCents: dailyUSD,
		CardJSON: cardBytes, RequiresReconfirm: nextReconfirm, Disabled: nextDisabled,
	})
	sig := strings.TrimSpace(in.CardSignature)
	signerDevice := strings.TrimSpace(in.SignedByDeviceID)
	if signerDevice == "" {
		signerDevice = strings.TrimSpace(in.CallerDeviceID)
	}
	var signedAt any
	if raises || sig != "" {
		if sig == "" {
			return nil, ErrCardSignatureRequired
		}
		if err := verifyBotCardSignatureTx(ctx, tx, userID, signerDevice, sig, id, cardBytes, nextVersion, !raises); err != nil {
			return nil, err
		}
		signedAt = time.Now().UTC()
	} else {
		if caller := strings.TrimSpace(in.CallerDeviceID); caller != "" {
			if err := requireConfirmedDeviceTx(ctx, tx, userID, caller); err != nil {
				return nil, err
			}
		}
		signerDevice = ""
		sig = ""
	}
	setArchived := in.Archived != nil
	archiveVal := setArchived && *in.Archived
	setDisabled := in.Disabled != nil
	disableVal := setDisabled && *in.Disabled
	updated, scanErr := scanOwnerBot(tx.QueryRowContext(ctx, `
		UPDATE owner_bots
		SET default_device_id = NULLIF($4,''),
			usual_space_id = NULLIF($5,''),
			name = $6, avatar = $7, thread_id = $8,
			provider = $9, model = $10, instructions = $11,
			permission_mode = $12, daily_minutes_limit = $13, daily_usd_limit_cents = $14,
			card_version = $15, card_json = $16::jsonb, card_signature = $17,
			signed_by_device_id = $18, signed_at = COALESCE($19, signed_at),
			requires_reconfirm = $20, is_lead = COALESCE($26, is_lead),
			disabled_at = CASE WHEN $21 = false THEN disabled_at WHEN $22 = true THEN COALESCE(disabled_at, now()) ELSE NULL END,
			archived_at = CASE WHEN $23 = false THEN archived_at WHEN $24 = true THEN COALESCE(archived_at, now()) ELSE NULL END,
			revision = revision + 1, updated_at = now()
		WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $25
		RETURNING `+ownerBotColumns,
		id, userID, serverID, defaultDevice, usualSpace,
		name, in.Avatar, threadID, provider, model, instructions,
		mode, dailyMin, dailyUSD,
		nextVersion, string(cardBytes), sig, signerDevice, signedAt,
		nextReconfirm, setDisabled, disableVal, setArchived, archiveVal, in.ExpectedRevision, in.IsLead))
	if isUniqueViolation(scanErr) {
		return nil, ErrLeadExists
	}
	if scanErr != nil {
		return nil, scanErr
	}
	if defaultDevice != cur.DefaultDeviceID {
		if err := moveBotTx(ctx, tx, updated); err != nil {
			return nil, err
		}
	}
	if err := saveBotCardVersionTx(ctx, tx, userID, updated.ID, updated.CardVersion, cardBytes, sig, signerDevice); err != nil {
		return nil, err
	}
	if cur.RequiresReconfirm && !nextReconfirm {
		if err := maybeClearGlobalBotReconfirmTx(ctx, tx, userID); err != nil {
			return nil, err
		}
	}
	return updated, nil
}
