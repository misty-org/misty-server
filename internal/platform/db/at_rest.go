package db

import (
	"encoding/json"
	"log"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) UseAtRest(data *security.AtRest) {
	db.atRestOnce.Do(func() {})
	db.atRest, db.atRestErr = data, nil
}

func (db *Database) dataAtRest() (*security.AtRest, error) {
	db.atRestOnce.Do(func() {
		db.atRest, db.atRestErr = security.AtRestFromEnv()
	})
	return db.atRest, db.atRestErr
}

func (db *Database) sealAtRest(table, column, rowID string, plain []byte) ([]byte, error) {
	data, err := db.dataAtRest()
	if err != nil {
		return nil, err
	}
	return data.Seal(table, column, rowID, plain)
}

func (db *Database) openAtRest(table, column, rowID string, sealed []byte) (json.RawMessage, error) {
	if sealed == nil {
		return nil, nil
	}
	data, err := db.dataAtRest()
	if err != nil {
		return nil, err
	}
	plain, err := data.Open(table, column, rowID, sealed)
	if err != nil {
		log.Printf("data at rest in %s.%s for %s can't be opened: %v", table, column, rowID, err)
		return nil, err
	}
	return plain, nil
}

const atRestOverhead = security.AtRestOverhead

func cleanAgentBody(raw json.RawMessage, limit int) ([]byte, error) {
	if len(raw) == 0 || len(raw) > limit || !json.Valid(raw) || string(raw) == "null" {
		return nil, ErrSpaceInvalid
	}
	return raw, nil
}
