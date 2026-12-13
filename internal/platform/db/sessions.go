package db

import (
	"github.com/misty-org/misty-server/internal/accounts"
)

const SessionTTL = accounts.SessionTTL

func TestingClearSessionCache() {}
func (db *Database) CreateSession(hash, user, jkt string) error {
	return db.accountStore().CreateSession(hash, user, jkt)
}
func (db *Database) GetSessionUserID(hash string) (string, error) {
	return db.accountStore().GetSessionUserID(hash)
}
func (db *Database) DeleteSession(hash string) error { return db.accountStore().DeleteSession(hash) }
