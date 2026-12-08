package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func words(value string) *string { return &value }

func TestSpaceTasksAreNumberedPerProjectAndMovedInOrder(t *testing.T) {
	f := newRolesFixture(t, "tasks")
	project, err := f.makeProject(t, f.crew, projectNamed("Website launch"))
	if err != nil || project.Key != "WEB" || project.Role != ProjectRoleAdmin || !project.CanManage {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
	if _, err := f.makeProject(t, f.crew, projectNamed("  ")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project was made without a name: %v", err)
	}
	f.join(t, f.crew, project.ID, f.rest, f.owner)
	second, err := f.makeProject(t, f.crew, projectNamed("Website launch"))
	if err != nil || second.Key != "WEB2" {
		t.Fatalf("a second project took the same key: %#v, %v", second, err)
	}
	first, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Build the homepage")})
	if err != nil || first.Number != 1 || first.Key != project.Key+"-1" || first.Status != "todo" || first.Priority != "none" {
		t.Fatalf("CreateSpaceTask() = %#v, %v", first, err)
	}
	next, err := f.database.CreateSpaceTask(f.ctx, f.rest.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("  Draft   the email ")})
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
	open, err := f.database.SpaceTasks(f.ctx, f.rest.ID, f.space.ID, SpaceTaskQuery{ProjectID: project.ID})
	if err != nil || len(open.Tasks) != 1 || open.Tasks[0].ID != next.ID {
		t.Fatalf("open tasks = %#v, %v", open, err)
	}
	closed, err := f.database.SpaceTasks(f.ctx, f.rest.ID, f.space.ID, SpaceTaskQuery{ProjectID: project.ID, Closed: true})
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
	input := projectNamed("Desktop beta")
	input.Key = words("dsk")
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, input)
	if err != nil || project.Key != "DSK" {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
	f.join(t, f.owner, project.ID, f.crew, f.rest)
	parent, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Ship the beta")})
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Sign the build"), ParentTaskID: &parent.ID})
	if err != nil || child.ParentTaskID != parent.ID {
		t.Fatalf("CreateSpaceTask(child) = %#v, %v", child, err)
	}
	grandchild, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Nested"), ParentTaskID: &child.ID})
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

func (f rolesFixture) join(t *testing.T, admin *User, projectID string, members ...*User) {
	t.Helper()
	for _, member := range members {
		if _, err := f.database.AddProjectMember(f.ctx, admin.ID, f.space.ID, projectID, member.ID, ""); err != nil {
			t.Fatalf("AddProjectMember(%s) = %v", member.Email, err)
		}
	}
}

func TestAProjectIsOpenOnlyToItsMembers(t *testing.T) {
	f := newRolesFixture(t, "project-members")
	project, err := f.makeProject(t, f.crew, projectNamed("Payments"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Rotate the keys")})
	if err != nil {
		t.Fatal(err)
	}
	for name, outsider := range map[string]*User{"the Space's owner": f.owner, "another member": f.rest} {
		projects, err := f.database.SpaceProjects(f.ctx, outsider.ID, f.space.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, seen := range projects {
			if seen.ID == project.ID {
				t.Fatalf("%s sees a project they aren't in", name)
			}
		}
		if _, err := f.database.SpaceTaskDetail(f.ctx, outsider.ID, f.space.ID, task.ID); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s read a task of a project they aren't in: %v", name, err)
		}
		if _, err := f.database.UpdateSpaceTask(f.ctx, outsider.ID, f.space.ID, task.ID, SpaceTaskInput{Title: words("Mine now")}); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s changed a task of a project they aren't in: %v", name, err)
		}
		if _, err := f.database.CreateSpaceTaskComment(f.ctx, outsider.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: "hi"}); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s commented on a task of a project they aren't in: %v", name, err)
		}
		if _, err := f.database.CreateSpaceTask(f.ctx, outsider.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Sneak")}); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s filed a task in a project they aren't in: %v", name, err)
		}
		if _, err := f.database.ProjectMembers(f.ctx, outsider.ID, f.space.ID, project.ID); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s listed the members of a project they aren't in: %v", name, err)
		}
		if _, err := f.database.AddProjectMember(f.ctx, outsider.ID, f.space.ID, project.ID, outsider.ID, ProjectRoleAdmin); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("%s added themselves to a project: %v", name, err)
		}
	}

	f.join(t, f.crew, project.ID, f.rest)
	if _, err := f.database.SpaceTaskDetail(f.ctx, f.rest.ID, f.space.ID, task.ID); err != nil {
		t.Fatalf("a member couldn't read the project's task: %v", err)
	}
	if _, err := f.database.AddProjectMember(f.ctx, f.rest.ID, f.space.ID, project.ID, f.owner.ID, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin added someone: %v", err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.rest.ID, f.space.ID, project.ID, SpaceProjectInput{Name: words("Renamed")}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin renamed the project: %v", err)
	}
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.crew.ID); !errors.Is(err, ErrLastProjectAdmin) {
		t.Fatalf("the last admin left their project: %v", err)
	}
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpaceTaskDetail(f.ctx, f.rest.ID, f.space.ID, task.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a removed member still reads the project's task: %v", err)
	}
	minEpoch, pending, err := f.database.ProjectKeyStateForTest(f.ctx, project.ID)
	if err != nil || minEpoch < 1 || !pending {
		t.Fatalf("removing a member didn't call for a new key: %d, %v, %v", minEpoch, pending, err)
	}
}

func TestANewSpaceStartsWithNoProject(t *testing.T) {
	f := newRolesFixture(t, "no-default-project")
	own := createTestSpace(t, f.database, f.ctx, f.rest.ID, "Own")
	projects, err := f.database.SpaceProjects(f.ctx, f.rest.ID, own.ID)
	if err != nil || len(projects) != 0 {
		t.Fatalf("a new Space came with Projects: %#v, %v", projects, err)
	}
	made, err := f.database.CreateSpaceProject(f.ctx, f.rest.ID, own.ID, projectNamed("Home"))
	if err != nil || made.OwnerUserID != f.rest.ID || made.Role != ProjectRoleAdmin {
		t.Fatalf("the Space's owner making a Project = %#v, %v", made, err)
	}
	if err := f.database.DeleteSpaceProject(f.ctx, f.rest.ID, own.ID, made.ID); err != nil {
		t.Fatalf("a Project in the Space couldn't be removed: %v", err)
	}
}

func TestOnlyThoseTheOwnerAllowsMakeProjects(t *testing.T) {
	f := newRolesFixture(t, "projects-create")
	if _, err := f.database.CreateSpaceProject(f.ctx, f.rest.ID, f.space.ID, projectNamed("Mine")); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member with no role made a Project: %v", err)
	}
	if _, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, projectNamed("Owner's")); err != nil {
		t.Fatalf("the Space's owner couldn't make a Project: %v", err)
	}
	admin := f.role(t, "Admins", PermissionAdministrator)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{admin.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, projectNamed("Admin's")); err != nil {
		t.Fatalf("an administrator couldn't make a Project: %v", err)
	}
	makers := f.role(t, "Makers", PermissionProjectsCreate)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{makers.ID}); err != nil {
		t.Fatal(err)
	}
	made, err := f.database.CreateSpaceProject(f.ctx, f.rest.ID, f.space.ID, projectNamed("Granted"))
	if err != nil || made.OwnerUserID != f.rest.ID {
		t.Fatalf("a member granted making Projects = %#v, %v", made, err)
	}
}

func TestAProjectNeedsOnlyAName(t *testing.T) {
	f := newRolesFixture(t, "project-name")
	project, err := f.makeProject(t, f.crew, SpaceProjectInput{Name: words("App")})
	if err != nil || project.Name != "App" || project.OwnerUserID != f.crew.ID {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
	if _, err := f.database.AddProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID, ProjectRoleMember); err != nil {
		t.Fatal(err)
	}
	listed, err := f.database.SpaceProjects(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || len(listed) != 1 || listed[0].ID != project.ID || listed[0].OwnerUserID != f.crew.ID {
		t.Fatalf("a member's view of the Project = %#v, %v", listed, err)
	}
}

func toneOf(value int) *int { return &value }
