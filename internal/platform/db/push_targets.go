package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	PushKindAPNs    = "apns"
	PushKindWebPush = "webpush"

	PushEnvironmentSandbox    = "sandbox"
	PushEnvironmentProduction = "production"

	maxPushMuted       = 500
	maxPushMutedLength = 200
	maxPushToken       = 512
	maxPushEndpoint    = 2048
)

var (
	ErrNotPhoneSession   = errors.New("push targets belong to phone sessions")
	ErrPushTargetInvalid = errors.New("push target invalid")
)

type PushTarget struct {
	Kind        string
	Environment string
	Token       string
	Endpoint    string
	P256DH      string
	Auth        string
}

type pushSecret struct {
	Token    string `json:"token,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	P256DH   string `json:"p256dh,omitempty"`
	Auth     string `json:"auth,omitempty"`
}

type PushFilter struct {
	Spaces string   `json:"spaces"`
	Muted  []string `json:"muted"`
	Agents string   `json:"agents"`
	Tasks  string   `json:"tasks"`
	Due    string   `json:"due"`
	// Timezone is the phone's own, so due dates are told in its morning.
	Timezone string `json:"timezone"`
}

func (t PushTarget) check(platform string) error {
	switch t.Kind {
	case PushKindAPNs:
		if platform != "ios" {
			return ErrPushTargetInvalid
		}
		if t.Environment != PushEnvironmentSandbox && t.Environment != PushEnvironmentProduction {
			return ErrPushTargetInvalid
		}
		if !hexToken(t.Token) || t.Endpoint != "" || t.P256DH != "" || t.Auth != "" {
			return ErrPushTargetInvalid
		}
	case PushKindWebPush:
		if platform != "android" {
			return ErrPushTargetInvalid
		}
		if t.Environment != "" || t.Token != "" {
			return ErrPushTargetInvalid
		}
		if t.Endpoint == "" || len(t.Endpoint) > maxPushEndpoint || t.P256DH == "" || len(t.P256DH) > 128 || t.Auth == "" || len(t.Auth) > 64 {
			return ErrPushTargetInvalid
		}
	default:
		return ErrPushTargetInvalid
	}
	return nil
}

func hexToken(token string) bool {
	if len(token) < 32 || len(token) > maxPushToken || len(token)%2 != 0 {
		return false
	}
	for _, r := range token {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

func lockPhoneSessionTx(ctx context.Context, tx *sql.Tx, userID, sessionHash string) (string, error) {
	if userID == "" || sessionHash == "" {
		return "", ErrSessionNotFound
	}
	var client, platform string
	err := tx.QueryRowContext(ctx, `SELECT client,platform FROM sessions
		WHERE token_hash=$1 AND user_id=$2 AND expires_at>now() AND last_used_at>now()-make_interval(secs => $3)
		FOR UPDATE`, sessionHash, userID, accounts.SessionIdleTTL.Seconds()).Scan(&client, &platform)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSessionNotFound
	}
	if err != nil {
		return "", err
	}
	if client != SessionClientPhone || (platform != "ios" && platform != "android") {
		return "", ErrNotPhoneSession
	}
	return platform, nil
}

func (db *Database) SetPushTarget(ctx context.Context, userID, sessionHash string, target PushTarget) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		platform, err := lockPhoneSessionTx(ctx, tx, userID, sessionHash)
		if err != nil {
			return err
		}
		if err := target.check(platform); err != nil {
			return err
		}
		var id string
		err = tx.QueryRowContext(ctx, `SELECT id FROM session_push_targets WHERE session_hash=$1 AND kind=$2`,
			sessionHash, target.Kind).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			id, err = "spt_"+strings.ReplaceAll(uuid.NewString(), "-", ""), nil
		}
		if err != nil {
			return err
		}
		plain, err := json.Marshal(pushSecret{Token: target.Token, Endpoint: target.Endpoint, P256DH: target.P256DH, Auth: target.Auth})
		if err != nil {
			return err
		}
		sealed, err := db.sealAtRest("session_push_targets", "secret", id, plain)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO session_push_targets(id,session_hash,user_id,kind,environment,secret)
			VALUES($1,$2,$3,$4,$5,$6)
			ON CONFLICT(session_hash,kind) DO UPDATE SET environment=EXCLUDED.environment,secret=EXCLUDED.secret,updated_at=now()`,
			id, sessionHash, userID, target.Kind, target.Environment, Bytes(sealed))
		return err
	})
}

func (db *Database) RemovePushTargets(ctx context.Context, userID, sessionHash string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockPhoneSessionTx(ctx, tx, userID, sessionHash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM session_push_targets WHERE session_hash=$1 AND user_id=$2`, sessionHash, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM notification_settings WHERE session_hash=$1 AND user_id=$2`, sessionHash, userID)
		return err
	})
}

func (f PushFilter) clean() (PushFilter, error) {
	switch f.Spaces {
	case "mentions", "all", "off":
	default:
		return PushFilter{}, ErrPushTargetInvalid
	}
	switch f.Agents {
	case "":
		f.Agents = "all"
	case "all", "needs_you", "off":
	default:
		return PushFilter{}, ErrPushTargetInvalid
	}
	switch f.Tasks {
	case "":
		f.Tasks = "all"
	case "all", "aimed", "off":
	default:
		return PushFilter{}, ErrPushTargetInvalid
	}
	switch f.Due {
	case "":
		f.Due = "day_before"
	case "off", "day", "day_before", "three_days":
	default:
		return PushFilter{}, ErrPushTargetInvalid
	}
	if f.Timezone != "" {
		if _, err := time.LoadLocation(f.Timezone); err != nil || len(f.Timezone) > 64 || f.Timezone == "Local" {
			return PushFilter{}, ErrPushTargetInvalid
		}
	}
	if len(f.Muted) > maxPushMuted {
		return PushFilter{}, ErrPushTargetInvalid
	}
	seen := map[string]bool{}
	muted := []string{}
	for _, id := range f.Muted {
		if id == "" || len(id) > maxPushMutedLength || !utf8.ValidString(id) || strings.ContainsAny(id, " \t\r\n") {
			return PushFilter{}, ErrPushTargetInvalid
		}
		if !seen[id] {
			seen[id] = true
			muted = append(muted, id)
		}
	}
	f.Muted = muted
	return f, nil
}

func (db *Database) SetPushFilter(ctx context.Context, userID, sessionHash string, filter PushFilter) error {
	filter, err := filter.clean()
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockPhoneSessionTx(ctx, tx, userID, sessionHash); err != nil {
			return err
		}
		muted, err := json.Marshal(filter.Muted)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO notification_settings(session_hash,user_id,spaces,muted,agents,tasks,due,timezone)
			VALUES($1,$2,$3,ARRAY(SELECT jsonb_array_elements_text($4::jsonb)),$5,$6,$7,$8)
			ON CONFLICT(session_hash) DO UPDATE SET spaces=EXCLUDED.spaces,muted=EXCLUDED.muted,agents=EXCLUDED.agents,
				tasks=EXCLUDED.tasks,due=EXCLUDED.due,timezone=EXCLUDED.timezone,updated_at=now()`,
			sessionHash, userID, filter.Spaces, string(muted), filter.Agents, filter.Tasks, filter.Due, filter.Timezone)
		return err
	})
}

func (db *Database) SessionPushFilter(ctx context.Context, sessionHash string) (PushFilter, bool, error) {
	filter := PushFilter{Spaces: "mentions", Muted: []string{}, Agents: "all", Tasks: "all", Due: "day_before"}
	found := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var muted []byte
		err := tx.QueryRowContext(ctx, `SELECT spaces,to_jsonb(muted),agents,tasks,due,timezone FROM notification_settings WHERE session_hash=$1`, sessionHash).
			Scan(&filter.Spaces, &muted, &filter.Agents, &filter.Tasks, &filter.Due, &filter.Timezone)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return json.Unmarshal(muted, &filter.Muted)
	})
	return filter, found, err
}
