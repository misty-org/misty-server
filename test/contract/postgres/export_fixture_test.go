package db

import (
	"context"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

type exportFixture struct {
	database *Database
	ctx      context.Context
	spaceID  string
	creator  string
	member   string
	owner    string
}

func newExportFixture(t *testing.T, prefix string) exportFixture {
	t.Helper()
	database := openTestDatabase(t)
	ctx := context.Background()
	owner, err := database.CreateUser(prefix+"-owner@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	creator, err := database.CreateUser(prefix+"-creator@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	member, err := database.CreateUser(prefix+"-member@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space, err := database.TestingCreateSpace(ctx, owner.ID, "Shared Space")
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{creator.ID, member.ID} {
		invite, inviteErr := database.TestingInviteToSpace(ctx, owner.ID, space.ID, userEmail(t, database, user))
		if inviteErr != nil {
			t.Fatal(inviteErr)
		}
		if _, respondErr := database.RespondToSpaceInvite(ctx, user, invite.ID, true); respondErr != nil {
			t.Fatal(respondErr)
		}
	}
	return exportFixture{
		database: database, ctx: ctx, spaceID: space.ID,
		creator: creator.ID, member: member.ID, owner: owner.ID,
	}
}

func userEmail(t *testing.T, database *Database, userID string) string {
	t.Helper()
	var email string
	if err := database.Conn.QueryRow(`SELECT email FROM users WHERE id=$1`, userID).Scan(&email); err != nil {
		t.Fatal(err)
	}
	return email
}
