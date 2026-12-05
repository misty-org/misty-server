package db

import (
	"testing"
)

const threadAgentID = "agent-crew-scout"

func newAgentFixture(t *testing.T, prefix string) rolesFixture {
	t.Helper()
	f := newRolesFixture(t, prefix)
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.crew.ID, f.space.ID, threadAgentID, "Scout"); err != nil {
		t.Fatalf("defining the crew's agent: %v", err)
	}
	return f
}

func givePersonalAgent(t *testing.T, f rolesFixture, userID, agentID, name string) {
	t.Helper()
	home := personalSpace(t, f.database, f.ctx, userID)
	if _, err := addTestSpaceAgent(f.ctx, f.database, userID, home.ID, agentID, name); err != nil {
		t.Fatalf("making %s's agent %s: %v", userID, agentID, err)
	}
}
