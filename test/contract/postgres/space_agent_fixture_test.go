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
