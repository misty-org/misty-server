package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
)

var ErrMCPAwaitingReview = errors.New("awaiting desktop review")

type MCPConnection struct {
	ID          string    `json:"id"`
	ClientName  string    `json:"client_name"`
	RedirectURI string    `json:"-"`
	Origin      string    `json:"origin"`
	Scope       string    `json:"scope"`
	SpaceID     string    `json:"space_id"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (d *Database) BeginMCPReview(ctx context.Context, request OAuthAuthCode, state string) (string, string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", err
	}
	code := base32.StdEncoding.EncodeToString(buf[:])[:12]
	finish, err := security.GenerateSecureToken()
	if err != nil {
		return "", "", err
	}
	err = d.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_connections WHERE id IN
   (SELECT id FROM oauth_connections WHERE expires_at <= now() ORDER BY expires_at LIMIT 100 FOR UPDATE SKIP LOCKED)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oauth_connections
   (id,client_id,redirect_uri,scope,resource,requested_space,browser_state,challenge,review_hash,finish_hash,status,expires_at)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending',now()+interval '10 minutes')`,
			uuid.NewString(), request.ClientID, request.RedirectURI, request.Scope, request.Resource, request.SpaceID, state,
			request.CodeChallenge, hashOAuthValue(code), hashOAuthValue(finish))
		return err
	})
	return code, finish, err
}

func (d *Database) LookupMCPReview(ctx context.Context, code string) (out MCPConnection, err error) {
	err = d.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT c.id,app.client_name,c.redirect_uri,c.scope,c.requested_space,c.expires_at
   FROM oauth_connections c JOIN oauth_clients app USING(client_id)
   WHERE review_hash=$1 AND status='pending' AND expires_at>now()`, hashOAuthValue(code)).
			Scan(&out.ID, &out.ClientName, &out.RedirectURI, &out.Scope, &out.SpaceID, &out.ExpiresAt)
	})
	return
}

// Atomically exchange a review code for one explicit decision. Recheck the
// account, Space and requested scope inside the same transaction as the write.
func (d *Database) DecideMCPReview(ctx context.Context, user, id, code, space, scope string, approve bool) error {
	return d.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, user); err != nil {
			return err
		}
		var result sql.Result
		var err error
		if approve {
			if scope != "mcp:read" && scope != "mcp:read mcp:write" {
				return ErrOAuthInvalidGrant
			}
			if _, err := requireSpaceMemberTx(ctx, tx, space, user); err != nil {
				return err
			}
			result, err = tx.ExecContext(ctx, `UPDATE oauth_connections SET status='approved', review_hash=NULL, user_id=$3, space_id=$4,scope=$5
     WHERE id=$1 AND review_hash=$2 AND status='pending' AND expires_at>now()
     AND (requested_space='' OR requested_space=$4) AND (scope=$5 OR $5='mcp:read')`, id, hashOAuthValue(code), user, space, scope)
		} else {
			result, err = tx.ExecContext(ctx, `UPDATE oauth_connections SET status='denied',review_hash=NULL
    WHERE id=$1 AND review_hash=$2 AND status='pending' AND expires_at>now()`, id, hashOAuthValue(code))
		}
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrOAuthInvalidGrant
		}
		return nil
	})
}

type MCPReturn struct{ RedirectURI, State, Code string }

func (d *Database) FinishMCPReview(ctx context.Context, finish string) (res MCPReturn, err error) {
	err = d.serviceTx(ctx, func(tx *sql.Tx) error {
		var status string
		var req OAuthAuthCode
		if err := tx.QueryRowContext(ctx, `SELECT id,status,client_id,redirect_uri,browser_state,challenge,scope,resource,COALESCE(user_id,''),COALESCE(space_id,'')
   FROM oauth_connections WHERE finish_hash=$1 AND expires_at>now() FOR UPDATE`, hashOAuthValue(finish)).
			Scan(&req.ConnectionID, &status, &req.ClientID, &req.RedirectURI, &res.State, &req.CodeChallenge, &req.Scope, &req.Resource, &req.UserID, &req.SpaceID); err != nil {
			return err
		}
		res.RedirectURI = req.RedirectURI
		switch status {
		case "pending":
			return ErrMCPAwaitingReview
		case "denied":
			_, err := tx.ExecContext(ctx, `DELETE FROM oauth_connections WHERE id=$1`, req.ConnectionID)
			return err
		case "approved":
			if err := requireActiveAccountTx(ctx, tx, req.UserID); err != nil {
				return err
			}
			if _, err := requireSpaceMemberTx(ctx, tx, req.SpaceID, req.UserID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE oauth_connections SET status='active',finish_hash=NULL,challenge='',browser_state='',expires_at=now()+interval '5 minutes' WHERE id=$1`, req.ConnectionID); err != nil {
				return err
			}
			raw, err := security.GenerateSecureToken()
			if err != nil {
				return err
			}
			res.Code = raw
			req.CodeChallengeMethod = "S256"
			req.ExpiresAt = time.Now().Add(5 * time.Minute)
			return insertOAuthAuthCode(ctx, tx, req, raw)
		default:
			return ErrOAuthInvalidGrant
		}
	})
	return
}

func (d *Database) MCPConnections(ctx context.Context, user string) ([]MCPConnection, error) {
	out := []MCPConnection{}
	err := d.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT c.id,app.client_name,c.redirect_uri,c.scope,c.space_id,c.expires_at
   FROM oauth_connections c JOIN oauth_clients app USING(client_id)
   WHERE user_id=$1 AND status IN ('approved','active') AND expires_at>now() ORDER BY c.created_at DESC`, user)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item MCPConnection
			if err := rows.Scan(&item.ID, &item.ClientName, &item.RedirectURI, &item.Scope, &item.SpaceID, &item.ExpiresAt); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

func (d *Database) RevokeMCPConnection(ctx context.Context, user, id string) error {
	return d.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM oauth_connections WHERE id=$1 AND user_id=$2`, id, user)
		return err
	})
}

func (d *Database) ValidateMCPConnection(ctx context.Context, id, user, client, space, scope, resource string) error {
	return d.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, user); err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, space, user); err != nil {
			return err
		}
		var ok bool
		return tx.QueryRowContext(ctx, `SELECT true FROM oauth_connections WHERE id=$1 AND user_id=$2 AND client_id=$3 AND space_id=$4 AND scope=$5 AND resource=$6 AND status='active' AND expires_at>now()`, id, user, client, space, scope, resource).Scan(&ok)
	})
}

func extendMCPConnection(ctx context.Context, tx *sql.Tx, id string, expires time.Time) error {
	if id == "" {
		return nil
	} // pre-migration token
	res, err := tx.ExecContext(ctx, `UPDATE oauth_connections SET expires_at=$2 WHERE id=$1 AND status='active' AND expires_at>now()`, id, expires)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrOAuthInvalidGrant
	}
	return nil
}
