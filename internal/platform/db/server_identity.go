package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
)

func generateServerID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return "srv_" + hex.EncodeToString(buf[:]), nil
}

func getOrInitServerIDTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var serverID string
	err := tx.QueryRowContext(ctx, `SELECT server_id FROM server_installation_state WHERE singleton = true`).Scan(&serverID)
	if err == nil && serverID != "" {
		return serverID, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	generated, err := generateServerID()
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO server_installation_state (singleton, server_id)
		VALUES (true, $1)
		ON CONFLICT (singleton) DO NOTHING
	`, generated); err != nil {
		return "", err
	}
	err = tx.QueryRowContext(ctx, `SELECT server_id FROM server_installation_state WHERE singleton = true`).Scan(&serverID)
	return serverID, err
}
