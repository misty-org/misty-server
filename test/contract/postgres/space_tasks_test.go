package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func words(value string) *string { return &value }

func TestSpaceTasksAreNumberedPerTeamAndMovedInOrder(t *testing.T) {
	f := newRolesFixture(t, "tasks")
	team, err := f.makeTeam(t, f.crew, teamNamed("Website launch"))
	if err != nil || team.Key != "WEB" || team.Role != TeamRoleAdmin || !team.CanManage {
		t.Fatalf("CreateSpaceTeam() = %#v, %v", team, err)
	}
	if _, err := f.makeTeam(t, f.crew, teamNamed("  ")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a team was made without a name: %v", err)
	}
	f.join(t, f.crew, team.ID, f.rest, f.owner)
	second, err := f.makeTeam(t, f.crew, teamNamed("Website launch"))
	if err != nil || second.Key != "WEB2" {
		t.Fatalf("a second team took the same key: %#v, %v", second, err)
	}
	first, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Build the homepage")})
	if err != nil || first.Number != 1 || first.Key != team.Key+"-1" || first.Status != "todo" || first.Priority != "none" {
		t.Fatalf("CreateSpaceTask() = %#v, %v", first, err)
	}
	next, err := f.database.CreateSpaceTask(f.ctx, f.rest.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("  Draft   the email ")})
	if err != nil || next.Number != 2 || next.Title != "Draft the email" || next.Rank <= first.Rank {
		t.Fatalf("CreateSpaceTask(second) = %#v, %v", next, err)
	}
	top := ""
	moved, err := f.database.UpdateSpaceTask(f.ctx, f.rest.ID, f.space.ID, next.ID, SpaceTaskInput{After: &top})
	if err != nil || moved.Rank >= first.Rank {
		t.Fatalf("moving to the top left rank %q after %q: %v", moved.Rank, first.Rank, err)
	}
	if _, err := f.database.UpdateSpaceTask(f.ctx, f.rest.ID, f.space.ID, next.ID, SpaceTaskInput{Revision: 1}); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("a stale write went through: %v", err)
	}
	done, err := f.database.UpdateSpaceTask(f.ctx, f.rest.ID, f.space.ID, first.ID, SpaceTaskInput{Status: words("done"), AssigneeUserID: &f.rest.ID})
	if err != nil || done.Status != "done" || done.CompletedAt == nil || done.AssigneeUserID != f.rest.ID {
		t.Fatalf("UpdateSpaceTask(done) = %#v, %v", done, err)
	}
	open, err := f.database.SpaceTasks(f.ctx, f.rest.ID, f.space.ID, SpaceTaskQuery{TeamID: team.ID})
	if err != nil || len(open.Tasks) != 1 || open.Tasks[0].ID != next.ID {
		t.Fatalf("open tasks = %#v, %v", open, err)
	}
	closed, err := f.database.SpaceTasks(f.ctx, f.rest.ID, f.space.ID, SpaceTaskQuery{TeamID: team.ID, Closed: true})
	if err != nil || len(closed.Tasks) != 1 || closed.Tasks[0].ID != first.ID {
		t.Fatalf("closed tasks = %#v, %v", closed, err)
	}
	if err := f.database.DeleteSpaceTask(f.ctx, f.rest.ID, f.space.ID, first.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleted someone else's task: %v", err)
	}
	if err := f.database.DeleteSpaceTask(f.ctx, f.owner.ID, f.space.ID, first.ID); err != nil {
		t.Fatalf("the owner couldn't delete a task: %v", err)
	}
}

func TestSpaceTaskDetailCarriesSubtasksCommentsAndActivity(t *testing.T) {
	f := newRolesFixture(t, "task-detail")
	input := teamNamed("Desktop beta")
	input.Key = words("dsk")
	team, err := f.database.CreateSpaceTeam(f.ctx, f.owner.ID, f.space.ID, input)
	if err != nil || team.Key != "DSK" {
		t.Fatalf("CreateSpaceTeam() = %#v, %v", team, err)
	}
	f.join(t, f.owner, team.ID, f.crew, f.rest)
	parent, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Ship the beta")})
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Sign the build"), ParentTaskID: &parent.ID})
	if err != nil || child.ParentTaskID != parent.ID {
		t.Fatalf("CreateSpaceTask(child) = %#v, %v", child, err)
	}
	grandchild, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Nested"), ParentTaskID: &child.ID})
	if err != nil || grandchild.ParentTaskID != child.ID {
		t.Fatalf("a subtask couldn't have a subtask: %#v, %v", grandchild, err)
	}
	if _, err := f.database.UpdateSpaceTask(f.ctx, f.owner.ID, f.space.ID, parent.ID, SpaceTaskInput{ParentTaskID: &grandchild.ID}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a task became its own grandchild's subtask: %v", err)
	}
	label, err := f.database.CreateSpaceTaskLabel(f.ctx, f.crew.ID, f.space.ID, SpaceTaskLabelInput{Name: words("Bug"), Tone: toneOf(6)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpdateSpaceTask(f.ctx, f.crew.ID, f.space.ID, parent.ID, SpaceTaskInput{LabelIDs: &[]string{label.ID}, Priority: words("urgent")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceTaskComment(f.ctx, f.crew.ID, f.space.ID, parent.ID, SpaceTaskCommentInput{Body: "On it"}); err != nil {
		t.Fatal(err)
	}
	detail, err := f.database.SpaceTaskDetail(f.ctx, f.rest.ID, f.space.ID, parent.ID)
	if err != nil || len(detail.Subtasks) != 1 || len(detail.Comments) != 1 || detail.Comments[0].CanEdit ||
		len(detail.Task.LabelIDs) != 1 || detail.Task.Priority != "urgent" || detail.Task.SubtaskCount != 1 {
		t.Fatalf("SpaceTaskDetail() = %#v, %v", detail, err)
	}
	kinds := map[string]bool{}
	for _, entry := range detail.Activity {
		kinds[entry.Kind] = true
	}
	if !kinds["created"] || !kinds["labels"] || !kinds["priority"] {
		t.Fatalf("activity kinds = %v", kinds)
	}
}

func (f rolesFixture) join(t *testing.T, admin *User, teamID string, members ...*User) {
	t.Helper()
	for _, member := range members {
		if _, err := f.database.AddTeamMember(f.ctx, admin.ID, f.space.ID, teamID, member.ID, ""); err != nil {
			t.Fatalf("AddTeamMember(%s) = %v", member.Email, err)
		}
	}
}

func TestAPrivateTeamIsOpenOnlyToItsMembers(t *testing.T) {
	f := newRolesFixture(t, "team-members")
	private := true
	team, err := f.makeTeam(t, f.crew, SpaceTeamInput{Name: words("Payments"), Private: &private})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Rotate the keys")})
	if err != nil {
		t.Fatal(err)
	}
	for name, outsider := range map[string]*User{"the Space's owner": f.owner, "another member": f.rest} {
		teams, err := f.database.SpaceTeams(f.ctx, outsider.ID, f.space.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, seen := range teams {
			if seen.ID == team.ID {
				t.Fatalf("%s sees a team they aren't in", name)
			}
		}
		if _, err := f.database.SpaceTaskDetail(f.ctx, outsider.ID, f.space.ID, task.ID); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s read a task of a team they aren't in: %v", name, err)
		}
		if _, err := f.database.UpdateSpaceTask(f.ctx, outsider.ID, f.space.ID, task.ID, SpaceTaskInput{Title: words("Mine now")}); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s changed a task of a team they aren't in: %v", name, err)
		}
		if _, err := f.database.CreateSpaceTaskComment(f.ctx, outsider.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: "hi"}); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s commented on a task of a team they aren't in: %v", name, err)
		}
		if _, err := f.database.CreateSpaceTask(f.ctx, outsider.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Sneak")}); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s filed a task in a team they aren't in: %v", name, err)
		}
		if _, err := f.database.TeamMembers(f.ctx, outsider.ID, f.space.ID, team.ID); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s listed the members of a team they aren't in: %v", name, err)
		}
		if _, err := f.database.AddTeamMember(f.ctx, outsider.ID, f.space.ID, team.ID, outsider.ID, TeamRoleAdmin); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s added themselves to a team: %v", name, err)
		}
	}

	f.join(t, f.crew, team.ID, f.rest)
	if _, err := f.database.SpaceTaskDetail(f.ctx, f.rest.ID, f.space.ID, task.ID); err != nil {
		t.Fatalf("a member couldn't read the team's task: %v", err)
	}
	if _, err := f.database.AddTeamMember(f.ctx, f.rest.ID, f.space.ID, team.ID, f.owner.ID, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin added someone: %v", err)
	}
	if _, err := f.database.UpdateSpaceTeam(f.ctx, f.rest.ID, f.space.ID, team.ID, SpaceTeamInput{Name: words("Renamed")}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin renamed the team: %v", err)
	}
	if err := f.database.RemoveTeamMember(f.ctx, f.crew.ID, f.space.ID, team.ID, f.crew.ID); !errors.Is(err, ErrLastTeamAdmin) {
		t.Fatalf("the last admin left their team: %v", err)
	}
	if err := f.database.RemoveTeamMember(f.ctx, f.crew.ID, f.space.ID, team.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpaceTaskDetail(f.ctx, f.rest.ID, f.space.ID, task.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a removed member still reads the team's task: %v", err)
	}
}

func TestAnOpenTeamIsThereForEveryoneToSeeAndJoin(t *testing.T) {
	f := newRolesFixture(t, "open-teams")
	team, err := f.makeTeam(t, f.crew, teamNamed("Payments"))
	if err != nil || team.Private || team.MemberCount != 1 {
		t.Fatalf("CreateSpaceTeam() = %#v, %v", team, err)
	}
	task, err := f.database.CreateSpaceTask(f.ctx, f.rest.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words("Pay the harbor"), AssigneeUserID: &f.rest.ID})
	if err != nil || task.AssigneeUserID != f.rest.ID {
		t.Fatalf("someone outside an open team couldn't file a task in it: %#v, %v", task, err)
	}
	if _, err := f.database.AddTeamMember(f.ctx, f.rest.ID, f.space.ID, team.ID, f.rest.ID, TeamRoleAdmin); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone made themselves an admin of a team: %v", err)
	}
	if _, err := f.database.AddTeamMember(f.ctx, f.rest.ID, f.space.ID, team.ID, f.rest.ID, ""); err != nil {
		t.Fatalf("someone couldn't join an open team: %v", err)
	}
	if err := f.database.RemoveTeamMember(f.ctx, f.rest.ID, f.space.ID, team.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	private := true
	closed, err := f.database.UpdateSpaceTeam(f.ctx, f.crew.ID, f.space.ID, team.ID, SpaceTeamInput{Private: &private})
	if err != nil || !closed.Private {
		t.Fatalf("UpdateSpaceTeam(private) = %#v, %v", closed, err)
	}
	detail, err := f.database.SpaceTaskDetail(f.ctx, f.crew.ID, f.space.ID, task.ID)
	if err != nil || detail.Task.AssigneeUserID != "" {
		t.Fatalf("a closed team left its task with someone who can't see it: %#v, %v", detail, err)
	}
	if _, err := f.database.SpaceTaskDetail(f.ctx, f.rest.ID, f.space.ID, task.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a closed team's task stayed open to someone outside: %v", err)
	}
}

func TestANewSpaceStartsWithATeamOfItsOwn(t *testing.T) {
	f := newRolesFixture(t, "default-team")
	own := createTestSpace(t, f.database, f.ctx, f.rest.ID, "Own")
	teams, err := f.database.SpaceTeams(f.ctx, f.rest.ID, own.ID)
	if err != nil || len(teams) != 1 || teams[0].Name != "Own" || teams[0].Key != "OWN" || !teams[0].IsDefault || teams[0].Role != TeamRoleAdmin {
		t.Fatalf("a new Space's teams = %#v, %v", teams, err)
	}
	if err := f.database.DeleteSpaceTeam(f.ctx, f.rest.ID, own.ID, teams[0].ID); !errors.Is(err, ErrLastTeam) {
		t.Fatalf("a Space lost its only team: %v", err)
	}
	made, err := f.database.CreateSpaceTeam(f.ctx, f.rest.ID, own.ID, teamNamed("Home"))
	if err != nil || made.OwnerUserID != f.rest.ID || made.Role != TeamRoleAdmin {
		t.Fatalf("the Space's owner making a Team = %#v, %v", made, err)
	}
	if err := f.database.DeleteSpaceTeam(f.ctx, f.rest.ID, own.ID, teams[0].ID); err != nil {
		t.Fatalf("a Team in the Space couldn't be removed: %v", err)
	}
	if teams, err = f.database.SpaceTeams(f.ctx, f.rest.ID, own.ID); err != nil || len(teams) != 1 || !teams[0].IsDefault {
		t.Fatalf("no team took the first one's place: %#v, %v", teams, err)
	}
	seen, err := f.database.SpaceTeams(f.ctx, f.crew.ID, f.space.ID)
	if err != nil || len(seen) != 1 || seen[0].Role != TeamRoleMember || seen[0].MemberCount != 3 {
		t.Fatalf("those who join a Space aren't in its team: %#v, %v", seen, err)
	}
}

func TestOnlyThoseTheOwnerAllowsMakeTeams(t *testing.T) {
	f := newRolesFixture(t, "teams-create")
	if _, err := f.database.CreateSpaceTeam(f.ctx, f.rest.ID, f.space.ID, teamNamed("Mine")); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member with no role made a Team: %v", err)
	}
	if _, err := f.database.CreateSpaceTeam(f.ctx, f.owner.ID, f.space.ID, teamNamed("Owner's")); err != nil {
		t.Fatalf("the Space's owner couldn't make a Team: %v", err)
	}
	admin := f.role(t, "Admins", PermissionAdministrator)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{admin.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceTeam(f.ctx, f.crew.ID, f.space.ID, teamNamed("Admin's")); err != nil {
		t.Fatalf("an administrator couldn't make a Team: %v", err)
	}
	makers := f.role(t, "Makers", PermissionTeamsCreate)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{makers.ID}); err != nil {
		t.Fatal(err)
	}
	made, err := f.database.CreateSpaceTeam(f.ctx, f.rest.ID, f.space.ID, teamNamed("Granted"))
	if err != nil || made.OwnerUserID != f.rest.ID {
		t.Fatalf("a member granted making Teams = %#v, %v", made, err)
	}
}

func TestATeamNeedsOnlyAName(t *testing.T) {
	f := newRolesFixture(t, "team-name")
	team, err := f.makeTeam(t, f.crew, SpaceTeamInput{Name: words("App")})
	if err != nil || team.Name != "App" || team.OwnerUserID != f.crew.ID {
		t.Fatalf("CreateSpaceTeam() = %#v, %v", team, err)
	}
	if _, err := f.database.AddTeamMember(f.ctx, f.crew.ID, f.space.ID, team.ID, f.rest.ID, TeamRoleMember); err != nil {
		t.Fatal(err)
	}
	listed, err := f.database.SpaceTeams(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || len(listed) != 2 || listed[1].ID != team.ID || listed[1].OwnerUserID != f.crew.ID {
		t.Fatalf("a member's view of the Team = %#v, %v", listed, err)
	}
}

func toneOf(value int) *int { return &value }
