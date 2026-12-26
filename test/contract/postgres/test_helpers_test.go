package db

import (
	"context"
	"fmt"
)

import (
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func openTestDatabase(t *testing.T) *Database {
	t.Helper()
	return testkit.OpenDatabase(t)
}

func createTestSpace(t *testing.T, database *Database, ctx context.Context, ownerUserID, name string) *Space {
	t.Helper()
	space, err := database.TestingCreateSpace(ctx, ownerUserID, name)
	if err != nil {
		t.Fatalf("CreateSpace(%q) error = %v", name, err)
	}
	return space
}

func newPeople(t *testing.T, database *Database, prefix string, n int) []*User {
	t.Helper()
	people := make([]*User, n)
	for index := range people {
		name := fmt.Sprintf("%s_%d", prefix, index)
		user, err := database.CreateUserWithUsername(name, name+"@example.com", "password123")
		if err != nil {
			t.Fatal(err)
		}
		people[index] = user
	}
	return people
}

func teamNamed(name string) SpaceTeamInput {
	return SpaceTeamInput{Name: &name}
}

func letMakeTeams(ctx context.Context, database *Database, spaceID, userID string) error {
	members, err := database.SpaceMembers(ctx, userID, spaceID)
	if err != nil {
		return err
	}
	owner, current := "", []string{}
	for _, member := range members {
		if member.Role == "owner" {
			owner = member.UserID
		}
		if member.UserID == userID {
			current = member.RoleIDs
		}
	}
	if owner == "" || owner == userID {
		return nil
	}
	roles, err := database.SpaceRoles(ctx, owner, spaceID)
	if err != nil {
		return err
	}
	roleID := ""
	for _, role := range roles {
		if role.Name == "Team makers" {
			roleID = role.ID
		}
	}
	if roleID == "" {
		name, permissions := "Team makers", []string{PermissionTeamsCreate}
		role, err := database.CreateSpaceRole(ctx, owner, spaceID, SpaceRoleInput{Name: &name, Permissions: &permissions})
		if err != nil {
			return err
		}
		roleID = role.ID
	}
	for _, id := range current {
		if id == roleID {
			return nil
		}
	}
	_, err = database.SetSpaceMemberRoles(ctx, owner, spaceID, userID, append(append([]string{}, current...), roleID))
	return err
}

func (f rolesFixture) makeTeam(t *testing.T, by *User, input SpaceTeamInput) (*SpaceTeam, error) {
	t.Helper()
	if err := letMakeTeams(f.ctx, f.database, f.space.ID, by.ID); err != nil {
		t.Fatalf("letting %s make Teams: %v", by.Email, err)
	}
	return f.database.CreateSpaceTeam(f.ctx, by.ID, f.space.ID, input)
}

func boundSession(userID, sid, refresh string) NewSession {
	return NewSession{SessionHash: security.HashToken(sid), RefreshHash: security.HashToken(refresh), UserID: userID,
		JKT: testkit.TestThumbprint, Client: SessionClientCLI, Expires: time.Now().Add(time.Hour)}
}
