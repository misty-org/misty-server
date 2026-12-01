package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func words(value string) *string { return &value }

func TestSpaceTasksAreNumberedPerProjectAndMovedInOrder(t *testing.T) {
	f := newRolesFixture(t, "tasks")
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Website launch"), GitHubRepo: words("https://github.com/acme/site.git")})
	if err != nil || project.Key != "WEB" || project.GitHubRepo != "acme/site" {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
	if _, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("  "), GitHubRepo: words(" ")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project was made with neither a repository nor a name: %v", err)
	}
	second, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Website launch"), GitHubRepo: words("acme/site")})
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
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{Name: words("Desktop beta"), Key: words("dsk"), GitHubRepo: words("acme/desktop")})
	if err != nil || project.Key != "DSK" {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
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

func TestReportedPullRequestsMoveTheTasksTheyName(t *testing.T) {
	f := newRolesFixture(t, "task-github")
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{Key: words("WEB"), GitHubRepo: words("acme/web")})
	if err != nil || project.Name != "web" {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
	task, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Fix the menu")})
	if err != nil {
		t.Fatal(err)
	}
	opened := GitHubPullRequestEvent{Number: 144, Title: "Close the menu on navigation", Body: "Fixes web-1", Branch: "scout/web-1-menu", Author: "scout"}
	changed, err := f.database.ApplyProjectPullRequests(f.ctx, f.crew.ID, f.space.ID, project.ID, []GitHubPullRequestEvent{opened})
	if err != nil || changed != 1 {
		t.Fatalf("ApplyProjectPullRequests(opened) = %d, %v", changed, err)
	}
	detail, err := f.database.SpaceTaskDetail(f.ctx, f.owner.ID, f.space.ID, task.ID)
	if err != nil || detail.Task.Status != "in_progress" || len(detail.Task.PullRequests) != 1 || !detail.Task.PullRequests[0].Closes ||
		detail.Task.PullRequests[0].URL != "https://github.com/acme/web/pull/144" {
		t.Fatalf("after opening = %#v, %v", detail.Task, err)
	}
	if changed, err := f.database.ApplyProjectPullRequests(f.ctx, f.rest.ID, f.space.ID, project.ID, []GitHubPullRequestEvent{opened}); err != nil || changed != 0 {
		t.Fatalf("reporting the same pull request again changed %d tasks: %v", changed, err)
	}
	merged := opened
	merged.Closed, merged.Merged = true, true
	now := time.Now()
	merged.MergedAt = &now
	if _, err := f.database.ApplyProjectPullRequests(f.ctx, f.crew.ID, f.space.ID, project.ID, []GitHubPullRequestEvent{merged}); err != nil {
		t.Fatal(err)
	}
	detail, err = f.database.SpaceTaskDetail(f.ctx, f.owner.ID, f.space.ID, task.ID)
	if err != nil || detail.Task.Status != "done" || detail.Task.PullRequests[0].State != "merged" {
		t.Fatalf("after merging = %#v, %v", detail.Task, err)
	}
}

func TestSpaceProjectsMayStartWithoutARepository(t *testing.T) {
	f := newRolesFixture(t, "task-no-repo")
	if _, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project was made with neither a repository nor a name: %v", err)
	}
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{Name: words("Launch plan")})
	if err != nil || project.GitHubRepo != "" || project.Name != "Launch plan" || project.Key != "LAU" {
		t.Fatalf("CreateSpaceProject(no repository) = %#v, %v", project, err)
	}
	task, err := f.database.CreateSpaceTask(f.ctx, f.owner.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: words("Write the announcement")})
	if err != nil {
		t.Fatal(err)
	}
	opened := GitHubPullRequestEvent{Number: 3, Title: "Announcement", Body: "Fixes LAU-1", Branch: "scout/lau-1"}
	if _, err := f.database.ApplyProjectPullRequests(f.ctx, f.owner.ID, f.space.ID, project.ID, []GitHubPullRequestEvent{opened}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("pull requests were reported for a project without a repository: %v", err)
	}
	linked := GitHubPullRequestEvent{Repo: "acme/launch", Number: 3, URL: "https://github.com/acme/launch/pull/3"}
	if _, err := f.database.LinkSpaceTaskPullRequest(f.ctx, f.owner.ID, f.space.ID, task.ID, "", linked); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a pull request was linked to a task whose project has no repository: %v", err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.rest.ID, f.space.ID, project.ID, SpaceProjectInput{GitHubRepo: words("acme/launch")}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member set the repository of someone else's project: %v", err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectInput{GitHubRepo: words("not a repository")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a malformed repository was set: %v", err)
	}
	linkedLater, err := f.database.UpdateSpaceProject(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectInput{GitHubRepo: words("https://github.com/acme/launch.git")})
	if err != nil || linkedLater.GitHubRepo != "acme/launch" || linkedLater.Revision != project.Revision+1 {
		t.Fatalf("UpdateSpaceProject(repository) = %#v, %v", linkedLater, err)
	}
	same, err := f.database.UpdateSpaceProject(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectInput{GitHubRepo: words("acme/launch")})
	if err != nil || same.GitHubRepo != "acme/launch" {
		t.Fatalf("setting the same repository again = %#v, %v", same, err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectInput{GitHubRepo: words("acme/other")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project's repository was changed: %v", err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectInput{GitHubRepo: words("")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project's repository was cleared: %v", err)
	}
	changed, err := f.database.ApplyProjectPullRequests(f.ctx, f.crew.ID, f.space.ID, project.ID, []GitHubPullRequestEvent{opened})
	if err != nil || changed != 1 {
		t.Fatalf("ApplyProjectPullRequests(after the repository was set) = %d, %v", changed, err)
	}
}

func toneOf(value int) *int { return &value }
