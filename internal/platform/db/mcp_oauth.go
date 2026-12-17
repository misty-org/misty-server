package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/platform/security"
)

var (
	ErrOAuthInvalidClient = errors.New("invalid oauth client")
	ErrOAuthInvalidGrant  = errors.New("invalid oauth grant")
)

type OAuthClient struct {
	ClientID                string    `json:"client_id"`
	ClientName              string    `json:"client_name"`
	RedirectURIs            []string  `json:"redirect_uris"`
	GrantTypes              []string  `json:"grant_types"`
	ResponseTypes           []string  `json:"response_types"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method"`
	Scope                   string    `json:"scope"`
	ClientSecretHash        string    `json:"-"`
	CreatedAt               time.Time `json:"created_at"`
}

type OAuthClientCreateInput struct {
	ClientName              string
	RedirectURIs            []string
	GrantTypes              []string
	ResponseTypes           []string
	TokenEndpointAuthMethod string
	Scope                   string
}

type OAuthAuthCode struct {
	ConnectionID        string
	ClientID            string
	UserID              string
	SpaceID             string
	RedirectURI         string
	Scope               string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
	ExpiresAt           time.Time
}

type OAuthRefreshToken struct {
	ConnectionID string
	ClientID     string
	UserID       string
	SpaceID      string
	Scope        string
	Resource     string
	ExpiresAt    time.Time
}

func hashOAuthValue(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func (db *Database) CreateOAuthClient(ctx context.Context, in OAuthClientCreateInput) (*OAuthClient, string, error) {
	name := strings.TrimSpace(in.ClientName)
	if name == "" || len(name) > 120 {
		return nil, "", ErrOAuthInvalidClient
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 10 {
		return nil, "", ErrOAuthInvalidClient
	}
	cleanRedirects := make([]string, 0, len(in.RedirectURIs))
	for _, uri := range in.RedirectURIs {
		trimmed := strings.TrimSpace(uri)
		if trimmed == "" || len(trimmed) > 512 {
			return nil, "", ErrOAuthInvalidClient
		}
		cleanRedirects = append(cleanRedirects, trimmed)
	}
	grantTypes := in.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	responseTypes := in.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	authMethod := strings.TrimSpace(in.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" && authMethod != "client_secret_post" && authMethod != "client_secret_basic" {
		return nil, "", ErrOAuthInvalidClient
	}
	rawSecret := ""
	secretHash := ""
	if authMethod != "none" {
		tok, err := security.GenerateSecureToken()
		if err != nil {
			return nil, "", err
		}
		rawSecret = "mcs_" + tok
		secretHash = hashOAuthValue(rawSecret)
	}
	client := &OAuthClient{
		ClientID:                "mcl_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		ClientName:              name,
		RedirectURIs:            cleanRedirects,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: authMethod,
		Scope:                   strings.TrimSpace(in.Scope),
		ClientSecretHash:        secretHash,
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO oauth_clients(
				client_id,client_secret_hash,client_name,redirect_uris,grant_types,response_types,token_endpoint_auth_method,scope
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`,
			client.ClientID, client.ClientSecretHash, client.ClientName,
			pq.Array(client.RedirectURIs), pq.Array(client.GrantTypes), pq.Array(client.ResponseTypes),
			client.TokenEndpointAuthMethod, client.Scope,
		).Scan(&client.CreatedAt)
	})
	if err != nil {
		return nil, "", err
	}
	return client, rawSecret, nil
}

func (db *Database) OAuthClientByID(ctx context.Context, clientID string) (*OAuthClient, error) {
	if strings.TrimSpace(clientID) == "" {
		return nil, ErrOAuthInvalidClient
	}
	client := &OAuthClient{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT client_id,client_secret_hash,client_name,redirect_uris,grant_types,response_types,token_endpoint_auth_method,scope,created_at
			FROM oauth_clients WHERE client_id=$1`, clientID).Scan(
			&client.ClientID, &client.ClientSecretHash, &client.ClientName,
			pq.Array(&client.RedirectURIs), pq.Array(&client.GrantTypes), pq.Array(&client.ResponseTypes),
			&client.TokenEndpointAuthMethod, &client.Scope, &client.CreatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOAuthInvalidClient
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (c *OAuthClient) HasRedirectURI(uri string) bool {
	return slices.Contains(c.RedirectURIs, uri)
}

func (c *OAuthClient) MatchesClientSecret(raw string) bool {
	if c.TokenEndpointAuthMethod == "none" {
		return true
	}
	return c.ClientSecretHash != "" && c.ClientSecretHash == hashOAuthValue(raw)
}

func (db *Database) CreateOAuthAuthCode(ctx context.Context, in OAuthAuthCode) (string, error) {
	rawCode, err := security.GenerateSecureToken()
	if err != nil {
		return "", err
	}
	if in.CodeChallengeMethod == "" {
		in.CodeChallengeMethod = "S256"
	}
	if in.ExpiresAt.IsZero() {
		in.ExpiresAt = time.Now().Add(5 * time.Minute)
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if in.ConnectionID == "" {
			if err := requireActiveAccountTx(ctx, tx, in.UserID); err != nil {
				return err
			}
			if _, err := requireSpaceMemberTx(ctx, tx, in.SpaceID, in.UserID); err != nil {
				return err
			}
			in.ConnectionID = uuid.NewString()
			if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_connections(id,status,client_id,user_id,space_id,redirect_uri,resource,scope,expires_at)
     VALUES ($1,'active',$2,$3,$4,$5,$6,$7,$8)`, in.ConnectionID, in.ClientID, in.UserID, in.SpaceID, in.RedirectURI, in.Resource, in.Scope, in.ExpiresAt); err != nil {
				return err
			}
		}
		return insertOAuthAuthCode(ctx, tx, in, rawCode)
	})
	if err != nil {
		return "", err
	}
	return rawCode, nil
}

func insertOAuthAuthCode(ctx context.Context, tx *sql.Tx, in OAuthAuthCode, rawCode string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO oauth_auth_codes(
				code_hash,client_id,user_id,space_id,redirect_uri,scope,code_challenge,code_challenge_method,resource,expires_at,connection_id
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,''))`,
		hashOAuthValue(rawCode), in.ClientID, in.UserID, in.SpaceID,
		in.RedirectURI, in.Scope, in.CodeChallenge, in.CodeChallengeMethod, in.Resource, in.ExpiresAt, in.ConnectionID,
	)
	return err
}

func (db *Database) ConsumeOAuthAuthCode(ctx context.Context, rawCode, clientID, redirectURI, codeVerifier, requestedResource string) (*OAuthAuthCode, error) {
	if strings.TrimSpace(rawCode) == "" || strings.TrimSpace(clientID) == "" {
		return nil, ErrOAuthInvalidGrant
	}
	var out OAuthAuthCode
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var consumedAt *time.Time
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(connection_id,''),client_id,user_id,space_id,redirect_uri,scope,code_challenge,code_challenge_method,resource,expires_at,consumed_at
			FROM oauth_auth_codes WHERE code_hash=$1 FOR UPDATE`, hashOAuthValue(rawCode)).Scan(
			&out.ConnectionID, &out.ClientID, &out.UserID, &out.SpaceID, &out.RedirectURI, &out.Scope,
			&out.CodeChallenge, &out.CodeChallengeMethod, &out.Resource, &out.ExpiresAt, &consumedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOAuthInvalidGrant
		}
		if err != nil {
			return err
		}
		if consumedAt != nil || time.Now().After(out.ExpiresAt) {
			return ErrOAuthInvalidGrant
		}
		if out.ClientID != clientID || out.RedirectURI != redirectURI || (requestedResource != "" && requestedResource != out.Resource) {
			return ErrOAuthInvalidGrant
		}
		if out.CodeChallengeMethod != "S256" || !security.VerifyPKCES256(codeVerifier, out.CodeChallenge) {
			return ErrOAuthInvalidGrant
		}
		_, err = tx.ExecContext(ctx, `UPDATE oauth_auth_codes SET consumed_at=now() WHERE code_hash=$1`, hashOAuthValue(rawCode))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) CreateOAuthRefreshToken(ctx context.Context, in OAuthRefreshToken) (string, error) {
	rawToken, err := security.GenerateSecureToken()
	if err != nil {
		return "", err
	}
	if in.ExpiresAt.IsZero() {
		in.ExpiresAt = time.Now().Add(30 * 24 * time.Hour)
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := extendMCPConnection(ctx, tx, in.ConnectionID, in.ExpiresAt); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oauth_refresh_tokens(
				token_hash,client_id,user_id,space_id,scope,resource,expires_at,connection_id
   ) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''))`,
			hashOAuthValue(rawToken), in.ClientID, in.UserID, in.SpaceID, in.Scope, in.Resource, in.ExpiresAt, in.ConnectionID,
		)
		return err
	})
	if err != nil {
		return "", err
	}
	return rawToken, nil
}

func (db *Database) RotateOAuthRefreshToken(ctx context.Context, rawToken, clientID, requestedResource string) (*OAuthRefreshToken, string, error) {
	if strings.TrimSpace(rawToken) == "" || strings.TrimSpace(clientID) == "" {
		return nil, "", ErrOAuthInvalidGrant
	}
	nextRaw, err := security.GenerateSecureToken()
	if err != nil {
		return nil, "", err
	}
	var out OAuthRefreshToken
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		var revokedAt *time.Time
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(connection_id,''),client_id,user_id,space_id,scope,resource,expires_at,revoked_at
			FROM oauth_refresh_tokens WHERE token_hash=$1 FOR UPDATE`, hashOAuthValue(rawToken)).Scan(
			&out.ConnectionID, &out.ClientID, &out.UserID, &out.SpaceID, &out.Scope, &out.Resource, &out.ExpiresAt, &revokedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOAuthInvalidGrant
		}
		if err != nil {
			return err
		}
		if revokedAt != nil || time.Now().After(out.ExpiresAt) || out.ClientID != clientID || (requestedResource != "" && requestedResource != out.Resource) {
			return ErrOAuthInvalidGrant
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_refresh_tokens SET revoked_at=now() WHERE token_hash=$1`, hashOAuthValue(rawToken)); err != nil {
			return err
		}
		nextExpires := time.Now().Add(30 * 24 * time.Hour)
		if err := extendMCPConnection(ctx, tx, out.ConnectionID, nextExpires); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO oauth_refresh_tokens(
				token_hash,client_id,user_id,space_id,scope,resource,expires_at,connection_id
   ) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''))`,
			hashOAuthValue(nextRaw), out.ClientID, out.UserID, out.SpaceID, out.Scope, out.Resource, nextExpires, out.ConnectionID,
		)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return &out, nextRaw, nil
}
