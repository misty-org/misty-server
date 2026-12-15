package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

const (
	bobAgentID = "agent-bob-on-his-computer"
)

type spaceAgentFixture struct {
	database   *Database
	alice, bob *User
	space      *Space
}

func newSpaceAgentFixture(t *testing.T) spaceAgentFixture {
	t.Helper()
	database := openTestDatabase(t)
	ctx := context.Background()
	alice, err := database.CreateUser("alice-space-agent@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := database.CreateUser("bob-space-agent@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space := createTestSpace(t, database, ctx, alice.ID, "Launch team")
	addTestSpaceMember(t, database, space.ID, bob.ID)
	project, err := projectForAgents(ctx, database, alice.ID, space.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.AddProjectMember(ctx, alice.ID, space.ID, project, bob.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := addTestSpaceAgent(ctx, database, bob.ID, space.ID, bobAgentID, "Researcher"); err != nil {
		t.Fatal(err)
	}
	return spaceAgentFixture{database: database, alice: alice, bob: bob, space: space}
}

func (f spaceAgentFixture) outsider(t *testing.T) *User {
	t.Helper()
	user, err := f.database.CreateUser("outsider-space-agent@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return user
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

func projectForAgents(ctx context.Context, database *Database, userID, spaceID string) (string, error) {
	projects, err := database.SpaceProjects(ctx, userID, spaceID)
	if err != nil {
		return "", err
	}
	if len(projects) > 0 {
		return projects[0].ID, nil
	}
	if err := letMakeProjects(ctx, database, spaceID, userID); err != nil {
		return "", err
	}
	project, err := database.CreateSpaceProject(ctx, userID, spaceID, projectNamed("Agents"))
	if err != nil {
		return "", err
	}
	return project.ID, nil
}

func addTestSpaceAgent(ctx context.Context, database *Database, userID, spaceID, agentID, name string) (*SpaceAgent, error) {
	project, err := projectForAgents(ctx, database, userID, spaceID)
	if err != nil {
		return nil, err
	}
	def := SpaceAgentDefinition{ProjectID: project, Name: name, EngineID: "claude", Instructions: "Check the sources."}
	if agents, err := database.SpaceAgents(ctx, userID, spaceID); err == nil {
		for _, agent := range agents {
			if agent.AgentID == agentID {
				def.Revision = agent.Revision
			}
		}
	}
	return database.PutSpaceAgent(ctx, userID, spaceID, agentID, def)
}

func (f spaceAgentFixture) grantAgentManager(t *testing.T) {
	t.Helper()
	name := "Agent managers"
	perms := []string{PermissionChannelsManage}
	role, err := f.database.CreateSpaceRole(context.Background(), f.alice.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &perms})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.SetSpaceMemberRoles(context.Background(), f.alice.ID, f.space.ID, f.bob.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
}

func nonMainAgents(agents []SpaceAgent, err error) ([]SpaceAgent, error) {
	var out []SpaceAgent
	for _, a := range agents {
		if !a.Main {
			out = append(out, a)
		}
	}
	return out, err
}

func TestSpacesKeepTheAgentsDefinedInThem(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	agents, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, f.space.ID))
	if err != nil || len(agents) != 1 {
		t.Fatalf("Launch team's agents = %#v, %v", agents, err)
	}
	got := agents[0]
	if got.AgentID != bobAgentID || got.AgentName != "Researcher" || got.OwnerKind != "space" || got.OwnerUserID != "" || got.CreatedByUserID != f.bob.ID || got.CreatedByName != f.bob.Username ||
		got.EngineID != "claude" || got.Instructions != "Check the sources." || got.Revision != 1 || string(got.Avatar) != "{}" {
		t.Fatalf("defined agent = %#v", got)
	}
	if !got.CanEdit || got.ProjectID == "" {
		t.Fatal("the Project's admin can't edit an agent in it")
	}
	renamed, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{
		Name: "Fact checker", EngineID: "codex", Avatar: []byte(`{"cloudVariant":"mint"}`), Revision: 1,
	})
	if err != nil || renamed.AgentName != "Fact checker" || renamed.EngineID != "codex" || renamed.Revision != 2 {
		t.Fatalf("renamed = %#v, %v", renamed, err)
	}
	if _, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{Name: "Stale", Revision: 1}); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("an edit from an old revision = %v", err)
	}
	if _, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{Name: "Planner", Revision: 2}); err != nil {
		t.Fatalf("the Project's admin editing = %v", err)
	}
	if _, err := addTestSpaceAgent(ctx, f.database, f.alice.ID, f.space.ID, "agent-alice", "Writer"); err != nil {
		t.Fatal(err)
	}
	if agents, err = nonMainAgents(f.database.SpaceAgents(ctx, f.bob.ID, f.space.ID)); err != nil || len(agents) != 2 {
		t.Fatalf("after Alice's agent = %#v, %v", agents, err)
	}
	if mine, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, "")); err != nil || len(mine) < 2 {
		t.Fatalf("/me/space-agents = %#v, %v", mine, err)
	}

	for _, bad := range []SpaceAgentDefinition{
		{Name: ""}, {Name: "   "}, {Name: strings.Repeat("n", 81)},
		{Name: "Engine", EngineID: "../claude"}, {Name: "Avatar", Avatar: []byte(`[1]`)},
		{Name: "Nested", Avatar: []byte(`{"key":{"secret":"x"}}`)}, {Name: "Long", Instructions: strings.Repeat("i", 100001)},
	} {
		bad.ProjectID = got.ProjectID
		if _, err := f.database.PutSpaceAgent(ctx, f.bob.ID, f.space.ID, "agent-bad", bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("defining %#v = %v", bad, err)
		}
	}
	if _, err := f.database.PutSpaceAgent(ctx, f.bob.ID, f.space.ID, strings.Repeat("i", 201), SpaceAgentDefinition{Name: "Name"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a long id = %v", err)
	}
	stranger, err := f.database.CreateUser("carol-space-agent@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addTestSpaceAgent(ctx, f.database, stranger.ID, f.space.ID, "agent-carol", "Writer"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("defining an agent in a Space its maker isn't in = %v", err)
	}
	if _, err := nonMainAgents(f.database.SpaceAgents(ctx, stranger.ID, f.space.ID)); err == nil {
		t.Fatal("someone outside the Space listed its agents")
	}
}

func TestOnlyWhoeverManagesTheSpaceAndBelongsToTheProjectChangesTheAgent(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	carol, err := f.database.CreateUser("carol-remove-agent@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	addTestSpaceMember(t, f.database, f.space.ID, carol.ID)
	agents, err := nonMainAgents(f.database.SpaceAgents(ctx, carol.ID, f.space.ID))
	if err != nil || len(agents) != 1 || agents[0].AgentID != bobAgentID || agents[0].CanEdit {
		t.Fatalf("a Space member's view of the Space's agents = %#v, %v", agents, err)
	}
	projectID := agents[0].ProjectID
	if _, err := f.database.PutSpaceAgent(ctx, carol.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{Name: "Mine now", Revision: 1}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("another member editing Bob's agent = %v", err)
	}
	if err := f.database.RemoveSpaceAgent(ctx, carol.ID, f.space.ID, bobAgentID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("another member removing Bob's agent = %v", err)
	}

	name, permissions := "Moderator", []string{PermissionMessagesManage, PermissionAdministrator}
	role, err := f.database.CreateSpaceRole(ctx, f.alice.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &permissions})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(ctx, f.alice.ID, f.space.ID, carol.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddProjectMember(ctx, f.alice.ID, f.space.ID, projectID, carol.ID, ""); err != nil {
		t.Fatal(err)
	}
	if agents, err := nonMainAgents(f.database.SpaceAgents(ctx, carol.ID, f.space.ID)); err != nil || len(agents) != 1 || !agents[0].CanEdit {
		t.Fatalf("an administrator's view = %#v, %v", agents, err)
	}
	if edited, err := f.database.PutSpaceAgent(ctx, carol.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{Name: "Moderated", Revision: 1}); err != nil || edited.CreatedByUserID != f.bob.ID {
		t.Fatalf("an administrator editing Bob's agent = %#v, %v", edited, err)
	}
	if edited, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{Name: "Owner's edit", Revision: 2}); err != nil || edited.CreatedByUserID != f.bob.ID {
		t.Fatalf("the Space's owner editing Bob's agent = %#v, %v", edited, err)
	}
	if edited, err := f.database.PutSpaceAgent(ctx, f.alice.ID, f.space.ID, bobAgentID, SpaceAgentDefinition{ProjectID: "space_project_elsewhere", Name: "Moved", Revision: 3}); err != nil || edited.ProjectID != projectID {
		t.Fatalf("an edit naming another Project moved the agent = %#v, %v", edited, err)
	}
	if err := f.database.RemoveSpaceAgent(ctx, carol.ID, f.space.ID, bobAgentID); err != nil {
		t.Fatalf("an administrator removing an agent = %v", err)
	}
	if agents, err := nonMainAgents(f.database.SpaceAgents(ctx, f.alice.ID, f.space.ID)); err != nil || len(agents) != 0 {
		t.Fatalf("agents after removal = %#v, %v", agents, err)
	}
}

func TestMentionsNameAgentsListedInTheSpace(t *testing.T) {
	f := newSpaceAgentFixture(t)
	ctx := context.Background()
	mention := func(agentID string) []MessageSpan {
		return []MessageSpan{{Type: "text", Text: "Can you check this? "}, {Type: "mention", AgentID: agentID, Label: "Researcher"}}
	}
	_, mentioned, err := f.database.TestingCreateSpaceMessage(ctx, f.alice.ID, f.space.ID, mention(bobAgentID), nil)
	if err != nil || len(mentioned) != 1 || mentioned[0] != bobAgentID {
		t.Fatalf("mention of a listed agent = %v, %v", mentioned, err)
	}
	if _, _, err := f.database.TestingCreateSpaceMessage(ctx, f.alice.ID, f.space.ID, mention("agent-nobody-listed"), nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("mention of an unlisted agent = %v", err)
	}
	f.grantAgentManager(t)
	if err := f.database.SetSpaceItemVisibility(ctx, f.bob.ID, f.space.ID, "agent", bobAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.TestingCreateSpaceMessage(ctx, f.alice.ID, f.space.ID, mention(bobAgentID), nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("mention of someone else's private agent = %v", err)
	}
	if _, _, err := f.database.TestingCreateSpaceMessage(ctx, f.bob.ID, f.space.ID, mention(bobAgentID), nil); err != nil {
		t.Fatalf("mention of your own private agent = %v", err)
	}
}
