package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	RunPassTokenPrefix = "mrp_"
	MaxRunPassTTL      = 2 * time.Hour
)

var (
	ErrRunPassInvalid = errors.New("bot run pass is invalid, expired, or revoked")
)

// BotActor identifies an acting Bot run attached to context for owner-only Space attribution.
type BotActor struct {
	BotID string
	RunID string
}

type botActorContextKey struct{}

func WithBotActor(ctx context.Context, actor BotActor) context.Context {
	if strings.TrimSpace(actor.BotID) == "" && strings.TrimSpace(actor.RunID) == "" {
		return ctx
	}
	return context.WithValue(ctx, botActorContextKey{}, BotActor{
		BotID: strings.TrimSpace(actor.BotID),
		RunID: strings.TrimSpace(actor.RunID),
	})
}

func BotActorFromContext(ctx context.Context) BotActor {
	if ctx == nil {
		return BotActor{}
	}
	actor, _ := ctx.Value(botActorContextKey{}).(BotActor)
	return actor
}

type OwnerBotRunPass struct {
	OwnerUserID     string     `json:"owner_user_id"`
	BotID           string     `json:"bot_id"`
	JobID           string     `json:"job_id"`
	DeviceID        string     `json:"device_id"`
	Capabilities    []string   `json:"capabilities"`
	AllowedSpaceIDs []string   `json:"allowed_space_ids"`
	ExpiresAt       time.Time  `json:"expires_at"`
	RevokedAt       *time.Time `json:"revoked_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

type IssueRunPassInput struct {
	BotID           string
	JobID           string
	DeviceID        string
	Capabilities    []string
	AllowedSpaceIDs []string
	TTL             time.Duration
}

type IssuedRunPass struct {
	Token string          `json:"token"`
	Pass  OwnerBotRunPass `json:"pass"`
}

func hashRunPassToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func cleanStringList(items []string, maxLen int) []string {
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || len(item) > maxLen || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func (db *Database) IssueRunPass(ctx context.Context, userID string, in IssueRunPassInput) (*IssuedRunPass, error) {
	botID := strings.TrimSpace(in.BotID)
	jobID := strings.TrimSpace(in.JobID)
	deviceID := strings.TrimSpace(in.DeviceID)
	if botID == "" || jobID == "" || deviceID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = MaxRunPassTTL
	}
	if ttl < time.Second || ttl > MaxRunPassTTL {
		return nil, ErrOwnerSyncInvalid
	}
	caps := cleanStringList(in.Capabilities, 128)
	spaces := cleanStringList(in.AllowedSpaceIDs, 128)
	capsJSON, err := json.Marshal(caps)
	if err != nil {
		return nil, err
	}
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return nil, err
	}
	token := RunPassTokenPrefix + base64.RawURLEncoding.EncodeToString(rawBytes)
	tokenHash := hashRunPassToken(token)
	expiresAt := time.Now().UTC().Add(ttl)

	var out *IssuedRunPass
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := botCanRunTx(ctx, tx, userID, botID); err != nil {
			return err
		}
		var jobState, jobBotID, jobDeviceID string
		err := tx.QueryRowContext(ctx, `SELECT state, bot_id, device_id FROM owner_bot_jobs
			WHERE id = $1 AND owner_user_id = $2`, jobID, userID).Scan(&jobState, &jobBotID, &jobDeviceID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if jobBotID != botID || jobDeviceID != deviceID {
			return ErrOwnerSyncForbidden
		}
		if jobState != "queued" && jobState != "running" && jobState != "waiting" {
			return ErrBotJobNotActive
		}
		var createdAt time.Time
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_run_passes (
				token_hash, owner_user_id, bot_id, job_id, device_id, capabilities, allowed_space_ids, expires_at
			) VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8)
			RETURNING created_at
		`, tokenHash, userID, botID, jobID, deviceID, string(capsJSON), pq.Array(spaces), expiresAt).Scan(&createdAt); err != nil {
			return err
		}
		out = &IssuedRunPass{
			Token: token,
			Pass: OwnerBotRunPass{
				OwnerUserID:     userID,
				BotID:           botID,
				JobID:           jobID,
				DeviceID:        deviceID,
				Capabilities:    caps,
				AllowedSpaceIDs: spaces,
				ExpiresAt:       expiresAt,
				CreatedAt:       createdAt,
			},
		}
		return nil
	})
	return out, err
}

func (db *Database) VerifyRunPass(ctx context.Context, rawToken string) (*OwnerBotRunPass, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, RunPassTokenPrefix) || len(rawToken) < len(RunPassTokenPrefix)+32 {
		return nil, ErrRunPassInvalid
	}
	tokenHash := hashRunPassToken(rawToken)
	var out *OwnerBotRunPass
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var (
			p               OwnerBotRunPass
			capsRaw         []byte
			revokedAt       sql.NullTime
			jobState        string
			botArchived     sql.NullTime
			botDisabled     sql.NullTime
			botReconfirm    bool
			globalReconfirm bool
			stopAllAt       sql.NullTime
			deviceRevoked   bool
		)
		err := tx.QueryRowContext(ctx, `
			SELECT p.owner_user_id, p.bot_id, p.job_id, p.device_id, p.capabilities, p.allowed_space_ids,
				p.expires_at, p.revoked_at, p.created_at,
				j.state, b.archived_at, b.disabled_at, b.requires_reconfirm,
				COALESCE(c.bots_require_reconfirm, false), c.stop_all_bots_at,
				COALESCE((SELECT d.revoked_at IS NOT NULL FROM account_devices d WHERE d.user_id = p.owner_user_id AND d.device_id = p.device_id), false)
			FROM owner_bot_run_passes p
			JOIN owner_bot_jobs j ON j.id = p.job_id
			JOIN owner_bots b ON b.id = p.bot_id
			LEFT JOIN account_bot_controls c ON c.user_id = p.owner_user_id
			WHERE p.token_hash = $1
		`, tokenHash).Scan(
			&p.OwnerUserID, &p.BotID, &p.JobID, &p.DeviceID, &capsRaw, pq.Array(&p.AllowedSpaceIDs),
			&p.ExpiresAt, &revokedAt, &p.CreatedAt,
			&jobState, &botArchived, &botDisabled, &botReconfirm,
			&globalReconfirm, &stopAllAt, &deviceRevoked,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunPassInvalid
		}
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if revokedAt.Valid || !p.ExpiresAt.After(now) || deviceRevoked ||
			botArchived.Valid || botDisabled.Valid || botReconfirm || globalReconfirm ||
			(jobState != "queued" && jobState != "running" && jobState != "waiting") ||
			(stopAllAt.Valid && !stopAllAt.Time.Before(p.CreatedAt)) {
			return ErrRunPassInvalid
		}
		if err := json.Unmarshal(capsRaw, &p.Capabilities); err != nil {
			return err
		}
		if p.Capabilities == nil {
			p.Capabilities = []string{}
		}
		if p.AllowedSpaceIDs == nil {
			p.AllowedSpaceIDs = []string{}
		}
		out = &p
		return nil
	})
	return out, err
}

func (db *Database) RevokeRunPassesForJob(ctx context.Context, userID, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE owner_bot_run_passes SET revoked_at = now()
			WHERE owner_user_id = $1 AND job_id = $2 AND revoked_at IS NULL`, userID, jobID)
		return err
	})
}

func (db *Database) RevokeAllRunPassesForUser(ctx context.Context, userID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE owner_bot_run_passes SET revoked_at = now()
			WHERE owner_user_id = $1 AND revoked_at IS NULL`, userID)
		return err
	})
}
