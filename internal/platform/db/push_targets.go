package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	PushKindAPNs         = "apns"
	PushKindAPNsStart    = "apns_start"
	PushKindAPNsActivity = "apns_activity"
	PushKindWebPush      = "webpush"

	PushEnvironmentSandbox    = "sandbox"
	PushEnvironmentProduction = "production"

	maxPushActivities  = 32
	maxPushMuted       = 500
	maxPushMutedLength = 200
	maxPushThreadID    = 128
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
	ThreadID    string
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
}

func (t PushTarget) check(platform string) error {
	switch t.Kind {
	case PushKindAPNs, PushKindAPNsStart, PushKindAPNsActivity:
		if platform != "ios" {
			return ErrPushTargetInvalid
		}
		if t.Environment != PushEnvironmentSandbox && t.Environment != PushEnvironmentProduction {
			return ErrPushTargetInvalid
		}
		if !hexToken(t.Token) || t.Endpoint != "" || t.P256DH != "" || t.Auth != "" {
			return ErrPushTargetInvalid
		}
		if (t.Kind == PushKindAPNsActivity) != (t.ThreadID != "") {
			return ErrPushTargetInvalid
		}
	case PushKindWebPush:
		if platform != "android" {
			return ErrPushTargetInvalid
		}
		if t.Environment != "" || t.Token != "" || t.ThreadID != "" {
			return ErrPushTargetInvalid
		}
		if t.Endpoint == "" || len(t.Endpoint) > maxPushEndpoint || t.P256DH == "" || len(t.P256DH) > 128 || t.Auth == "" || len(t.Auth) > 64 {
			return ErrPushTargetInvalid
		}
	default:
		return ErrPushTargetInvalid
	}
	if len(t.ThreadID) > maxPushThreadID || !utf8.ValidString(t.ThreadID) || strings.ContainsAny(t.ThreadID, "/ \t\r\n") {
		return ErrPushTargetInvalid
	}
	return nil
}

func hexToken(token string) bool {
	if len(token) < 32 || len(token) > maxPushToken || len(token)%2 != 0 {
		return false
	}
	for _, r := range token {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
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
		err = tx.QueryRowContext(ctx, `SELECT id FROM session_push_targets WHERE session_hash=$1 AND kind=$2 AND thread_id=$3`,
			sessionHash, target.Kind, target.ThreadID).Scan(&id)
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
		if _, err := tx.ExecContext(ctx, `INSERT INTO session_push_targets(id,session_hash,user_id,kind,environment,thread_id,secret)
			VALUES($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT(session_hash,kind,thread_id) DO UPDATE SET environment=EXCLUDED.environment,secret=EXCLUDED.secret,updated_at=now()`,
			id, sessionHash, userID, target.Kind, target.Environment, target.ThreadID, sealed); err != nil {
			return err
		}
		if target.Kind != PushKindAPNsActivity {
			return nil
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM session_push_targets WHERE id IN (
			SELECT id FROM session_push_targets WHERE session_hash=$1 AND kind='apns_activity'
			ORDER BY updated_at DESC, id OFFSET $2)`, sessionHash, maxPushActivities)
		return err
	})
}

func (db *Database) RemovePushActivity(ctx context.Context, userID, sessionHash, threadID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockPhoneSessionTx(ctx, tx, userID, sessionHash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM session_push_targets WHERE session_hash=$1 AND user_id=$2 AND kind='apns_activity' AND thread_id=$3`,
			sessionHash, userID, threadID)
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
		_, err := tx.ExecContext(ctx, `DELETE FROM session_push_filters WHERE session_hash=$1 AND user_id=$2`, sessionHash, userID)
		return err
	})
}

func (f PushFilter) clean() (PushFilter, error) {
	switch f.Spaces {
	case "mentions", "all", "off":
	default:
		return PushFilter{}, ErrPushTargetInvalid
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
	return PushFilter{Spaces: f.Spaces, Muted: muted}, nil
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
		_, err = tx.ExecContext(ctx, `INSERT INTO session_push_filters(session_hash,user_id,spaces,muted)
			VALUES($1,$2,$3,ARRAY(SELECT jsonb_array_elements_text($4::jsonb)))
			ON CONFLICT(session_hash) DO UPDATE SET spaces=EXCLUDED.spaces,muted=EXCLUDED.muted,updated_at=now()`,
			sessionHash, userID, filter.Spaces, string(muted))
		return err
	})
}

func (db *Database) SessionPushFilter(ctx context.Context, sessionHash string) (PushFilter, bool, error) {
	filter := PushFilter{Spaces: "mentions", Muted: []string{}}
	found := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var muted []byte
		err := tx.QueryRowContext(ctx, `SELECT spaces,to_jsonb(muted) FROM session_push_filters WHERE session_hash=$1`, sessionHash).
			Scan(&filter.Spaces, &muted)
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
