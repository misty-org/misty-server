package db

import (
	"context"
	"database/sql"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

type teamFixture struct {
	database   *Database
	alice, bob *User
	space      *Space
}

func newTeamFixture(t *testing.T) teamFixture {
	t.Helper()
	database := openTestDatabase(t)
	alice, err := database.CreateUser("alice-team@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := database.CreateUser("bob-team@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space := createTestSpace(t, database, context.Background(), alice.ID, "Launch team")
	addTestSpaceMember(t, database, space.ID, bob.ID)
	return teamFixture{database: database, alice: alice, bob: bob, space: space}
}

func addTestSpaceMember(t *testing.T, database *Database, spaceID, userID string) {
	t.Helper()
	if err := database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, spaceID, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
