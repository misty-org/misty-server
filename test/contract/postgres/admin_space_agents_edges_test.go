package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAdminAgentDefinitionsRefuseBadIDsRevisionsAndAvatars(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	good := SpaceAgentDefinition{Name: "Writer", EngineID: "claude"}
	for name, call := range map[string]func() error{
		"an empty id": func() error {
			_, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, "  ", good)
			return err
		},
		"a long id": func() error {
			_, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, strings.Repeat("a", 201), good)
			return err
		},
		"a huge avatar": func() error {
			def := good
			def.Avatar = json.RawMessage(`{"emoji":"` + strings.Repeat("x", 4100) + `"}`)
			_, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, "agent-avatar", def)
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("%s = %v, want ErrSpaceInvalid", name, err)
		}
	}
	stale := good
	stale.Revision = 3
	if _, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, "agent-never-made", stale); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("editing an agent that was never made = %v, want ErrSpaceNotFound", err)
	}
	if err := f.database.RemoveSpaceAgent(ctx, f.alice.ID, f.space.ID, "agent-never-made"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("removing an agent that was never made = %v, want ErrSpaceNotFound", err)
	}
	agents, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, f.space.ID))
	if err != nil || len(agents) != 1 || agents[0].AgentID != bobAgentID {
		t.Fatalf("agents after refused calls = %#v, %v", agents, err)
	}
}

func TestAdminAPrivateAgentIsGoneEvenForTheSpacesOwner(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	f.grantAgentManager(t)
	if err := f.database.SetSpaceItemVisibility(ctx, f.bob.ID, f.space.ID, "agent", bobAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID,
		SpaceAgentDefinition{Name: "Taken over", Revision: 1}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("the owner editing Bob's private agent = %v, want ErrSpaceNotFound", err)
	}
	if err := f.database.RemoveSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("the owner removing Bob's private agent = %v, want ErrSpaceNotFound", err)
	}
	if agents, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, f.space.ID)); err != nil || len(agents) != 0 {
		t.Fatalf("the owner's list = %#v, %v", agents, err)
	}
	mine, err := nonMainAgents(f.database.SpaceAgents(ctx, f.bob.ID, f.space.ID))
	if err != nil || len(mine) != 1 || mine[0].AgentName != "Researcher" || mine[0].Visibility != VisibilityPrivate {
		t.Fatalf("Bob's list = %#v, %v", mine, err)
	}
	if err := f.database.RemoveSpaceAgent(ctx, f.bob.ID, f.space.ID, bobAgentID); err != nil {
		t.Fatalf("Bob removing his own private agent = %v", err)
	}
}

func TestAdminSpaceAgentsAcrossEverySpaceAreOnlyTheViewersSpaces(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	other := createTestSpace(t, f.database, ctx, f.bob.ID, "Bob's own")
	if _, err := addTestSpaceAgent(ctx, f.database, f.bob.ID, other.ID, "agent-bob-elsewhere", "Elsewhere"); err != nil {
		t.Fatal(err)
	}
	bobs, err := nonMainAgents(f.database.SpaceAgents(ctx, f.bob.ID, ""))
	if err != nil || len(bobs) != 2 {
		t.Fatalf("Bob's agents everywhere = %#v, %v", bobs, err)
	}
	alices, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, ""))
	if err != nil || len(alices) != 1 || alices[0].SpaceID != f.space.ID {
		t.Fatalf("Alice's agents everywhere = %#v, %v", alices, err)
	}
	if _, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, other.ID)); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("Alice listing a Space she is not in = %v, want ErrSpaceForbidden", err)
	}
}
