package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

const (
	AccountTopicNewSignIn           = "security.new_sign_in"
	AccountTopicSessionRevoked      = "security.session_revoked"
	AccountTopicSecondFactorChanged = "security.second_factor_changed"

	signInKeyKeep   = 180 * 24 * time.Hour
	SessionsLink    = "misty://settings/sessions"
	securityEmailAt = "2006-01-02T15:04:05Z07:00"
)

type SignInAlerts struct {
	Email bool
}

func recordSignInKeyTx(ctx context.Context, tx *sql.Tx, session NewSession, alerts SignInAlerts) error {
	if session.Client == SessionClientHost {
		return nil
	}
	var inserted bool
	err := tx.QueryRowContext(ctx, `INSERT INTO account_sign_in_keys(user_id,dpop_jkt,name,client,platform) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(user_id,dpop_jkt) DO UPDATE SET name=EXCLUDED.name,client=EXCLUDED.client,platform=EXCLUDED.platform,last_seen_at=now()
		RETURNING xmax=0`, session.UserID, session.JKT, session.Name, session.Client, session.Platform).Scan(&inserted)
	if err != nil || !inserted {
		return err
	}
	var hadOthers bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_sign_in_keys WHERE user_id=$1 AND dpop_jkt<>$2)
		OR EXISTS(SELECT 1 FROM sessions WHERE user_id=$1 AND token_hash<>$3 AND expires_at>now())`,
		session.UserID, session.JKT, session.SessionHash).Scan(&hadOthers); err != nil || !hadOthers {
		return err
	}
	return securityAlertTx(ctx, tx, session.UserID, EmailNewSignIn, session.SessionHash, session.Name, session.Platform, alerts)
}

func securityAlertTx(ctx context.Context, tx *sql.Tx, userID, kind, sessionHash, name, platform string, alerts SignInAlerts) error {
	topic := AccountTopicNewSignIn
	if kind == EmailSessionRevoked {
		topic = AccountTopicSessionRevoked
	}
	var publicID string
	if err := tx.QueryRowContext(ctx, `SELECT misty_session_public_id($1)`, sessionHash).Scan(&publicID); err != nil {
		return err
	}
	if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: topic, SessionID: publicID, Name: name,
		Platform: platform}); err != nil {
		return err
	}
	if !alerts.Email {
		return nil
	}
	detail, err := json.Marshal(map[string]string{"name": name, "platform": platform, "at": time.Now().UTC().Format(securityEmailAt)})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO email_outbox(kind,user_id,recipient,link,detail)
		SELECT $1,id,email,$3,$4 FROM users WHERE id=$2 AND lifecycle_state='active' AND btrim(email)<>''`,
		kind, userID, SessionsLink, string(detail))
	return err
}

func notifyAccountEventTx(ctx context.Context, tx *sql.Tx, event AccountEvent) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `SELECT pg_notify('misty_account_events',$1)`, string(raw))
	return err
}

func (db *Database) NotifySecondFactorChanged(ctx context.Context, userID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicSecondFactorChanged})
	})
}

// A key past its time whose session still lives is looked at again a day later.
var signInKeyWorkerDeadline = fmt.Sprintf(`SELECT min(CASE
	WHEN EXISTS(SELECT 1 FROM sessions s WHERE s.user_id=k.user_id AND s.dpop_jkt=k.dpop_jkt)
	THEN GREATEST(k.last_seen_at+make_interval(secs => %[1]d),clock_timestamp()+interval '1 day')
	ELSE k.last_seen_at+make_interval(secs => %[1]d) END) FROM account_sign_in_keys k`, int64(signInKeyKeep/time.Second))

func (db *Database) PruneSignInKeys(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 5000 {
		limit = 1000
	}
	var pruned int64
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM account_sign_in_keys WHERE ctid IN (
			SELECT k.ctid FROM account_sign_in_keys k WHERE k.last_seen_at<now()-make_interval(secs => $1)
			AND NOT EXISTS(SELECT 1 FROM sessions s WHERE s.user_id=k.user_id AND s.dpop_jkt=k.dpop_jkt) LIMIT $2)`,
			signInKeyKeep.Seconds(), limit)
		if err != nil {
			return err
		}
		pruned, err = result.RowsAffected()
		return err
	})
	return int(pruned), err
}
