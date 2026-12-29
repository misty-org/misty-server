package db

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	RunPassTokenPrefix = "mrp_"
	MaxRunPassTTL      = 2 * time.Hour
	runPassTTL         = time.Hour
)

var ErrRunPassInvalid = errors.New("run pass is invalid, expired, or revoked")

// BotActor identifies the run behind a change in a Space. Only its owner is told.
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

// RunPass is what a computer calls the server with for one run. The server keeps only its hash.
type RunPass struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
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

func issueRunPassTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, ttl time.Duration) (RunPass, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return RunPass{}, err
	}
	pass := RunPass{Token: RunPassTokenPrefix + base64.RawURLEncoding.EncodeToString(raw), ExpiresAt: time.Now().UTC().Add(ttl)}
	_, err := tx.ExecContext(ctx, `INSERT INTO owner_run_passes(token_hash,owner_user_id,run_id,expires_at) VALUES($1,$2,$3,$4)`,
		hashRunPassToken(pass.Token), run.OwnerUserID, run.ID, pass.ExpiresAt)
	return pass, err
}

// RenewRunPass gives a run that is still going a new pass. The one it has works until it runs out. A run that only ended
// because its computer went quiet goes on again.
func (db *Database) RenewRunPass(ctx context.Context, userID, runID, deviceID string) (*StartedRun, error) {
	var out *StartedRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The same lock as a stop and the tidy job, so a pass never comes after either of them.
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		run, err := ownerRunTx(ctx, tx, userID, strings.TrimSpace(runID))
		if err != nil {
			return err
		}
		if run.DeviceID != deviceID {
			return ErrOwnerSyncForbidden
		}
		if err := requireConfirmedDeviceTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		if run, err = keepRunGoingTx(ctx, tx, run); err != nil {
			return err
		}
		pass, err := issueRunPassTx(ctx, tx, run, runPassTTL)
		out = &StartedRun{Run: run, Pass: pass}
		return err
	})
	return out, err
}

type IssueRunPassInput struct {
	BotID    string
	JobID    string
	DeviceID string
	// AllowedSpaceIDs are the only Spaces the pass works in. Nil is every one its owner is in, and empty is none.
	AllowedSpaceIDs []string
	TTL             time.Duration
}

type JobRunPass struct {
	OwnerUserID     string    `json:"owner_user_id"`
	BotID           string    `json:"bot_id"`
	JobID           string    `json:"job_id"`
	DeviceID        string    `json:"device_id"`
	AllowedSpaceIDs []string  `json:"allowed_space_ids"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type IssuedRunPass struct {
	Token string     `json:"token"`
	Pass  JobRunPass `json:"pass"`
}

// IssueRunPass gives a Bot's job its pass, for computers that don't register runs themselves yet.
func (db *Database) IssueRunPass(ctx context.Context, userID string, in IssueRunPassInput) (*IssuedRunPass, error) {
	start := StartRunInput{ID: strings.TrimSpace(in.JobID), Kind: "bot", BotID: strings.TrimSpace(in.BotID), DeviceID: strings.TrimSpace(in.DeviceID)}
	start.JobID = start.ID
	ttl := cmp.Or(in.TTL, MaxRunPassTTL)
	if start.ID == "" || start.BotID == "" || start.DeviceID == "" || ttl < time.Second || ttl > MaxRunPassTTL {
		return nil, ErrOwnerSyncInvalid
	}
	start.SpaceIDs = cleanSpaceIDs(in.AllowedSpaceIDs)
	var out *IssuedRunPass
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		if err := requireConfirmedDeviceTx(ctx, tx, userID, start.DeviceID); err != nil {
			return err
		}
		allowed, err := botRunSpacesTx(ctx, tx, userID, start)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT session_id,title FROM owner_bot_jobs WHERE id=$1`, start.ID).Scan(&start.SessionID, &start.Title); err != nil {
			return err
		}
		run, err := startRunTx(ctx, tx, userID, start)
		if err != nil {
			return err
		}
		spaceIDs := sharedSpaces(sharedSpaces(start.SpaceIDs, allowed), run.SpaceIDs)
		if _, err := tx.ExecContext(ctx, `UPDATE owner_runs SET space_ids=$2 WHERE id=$1`, run.ID, textArray(spaceIDs)); err != nil {
			return err
		}
		pass, err := issueRunPassTx(ctx, tx, run, ttl)
		if err != nil {
			return err
		}
		out = &IssuedRunPass{Token: pass.Token, Pass: JobRunPass{OwnerUserID: userID, BotID: run.BotID, JobID: run.JobID, DeviceID: run.DeviceID,
			AllowedSpaceIDs: spaceIDs, ExpiresAt: pass.ExpiresAt}}
		return tellRunTx(ctx, tx, userID, run.ID)
	})
	return out, err
}

// VerifyRunPass answers the run a pass belongs to while it still works: the run goes on, its computer is still the
// owner's, the account isn't suspended, and no Bot around it was turned off.
func (db *Database) VerifyRunPass(ctx context.Context, rawToken string) (*OwnerRun, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, RunPassTokenPrefix) || len(rawToken) < len(RunPassTokenPrefix)+32 {
		return nil, ErrRunPassInvalid
	}
	var run *OwnerRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		run, err = scanOwnerRun(tx.QueryRowContext(ctx, `SELECT `+ownerRunColumns+` FROM owner_runs r WHERE r.state='running' AND r.stopped_at IS NULL
			AND r.id=(SELECT p.run_id FROM owner_run_passes p WHERE p.token_hash=$1 AND p.revoked_at IS NULL AND p.expires_at>now())
			AND EXISTS (SELECT 1 FROM users u WHERE u.id=r.owner_user_id AND u.lifecycle_state='active')
			AND NOT EXISTS (SELECT 1 FROM account_controls a WHERE a.user_id=r.owner_user_id AND a.suspended_at IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM account_devices d WHERE d.user_id=r.owner_user_id AND d.device_id=r.device_id AND d.revoked_at IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM owner_runs m JOIN owner_bots b ON b.id=m.bot_id LEFT JOIN account_bot_controls c ON c.user_id=m.owner_user_id
				WHERE m.id IN (r.id,r.parent_run_id,r.root_run_id) AND (b.archived_at IS NOT NULL OR b.disabled_at IS NOT NULL OR b.requires_reconfirm
					OR COALESCE(c.bots_require_reconfirm,false)))
			AND (r.job_id='' OR EXISTS (SELECT 1 FROM owner_bot_jobs j WHERE j.id=r.job_id AND j.state IN ('queued','running','waiting')))`,
			hashRunPassToken(rawToken)))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRunPassInvalid
		}
		return err
	})
	return run, err
}

func revokeRunPassesTx(ctx context.Context, tx *sql.Tx, runIDs []string) error {
	_, err := tx.ExecContext(ctx, `UPDATE owner_run_passes SET revoked_at=now() WHERE run_id=ANY($1) AND revoked_at IS NULL`, pq.Array(runIDs))
	return err
}
