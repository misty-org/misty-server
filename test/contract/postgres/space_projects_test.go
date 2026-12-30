package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f rolesFixture) home(t *testing.T) SpaceTeam {
	t.Helper()
	teams, err := f.database.SpaceTeams(f.ctx, f.owner.ID, f.space.ID)
	if err != nil || len(teams) == 0 {
		t.Fatalf("the Space's teams = %#v, %v", teams, err)
	}
	return teams[0]
}

func (f rolesFixture) task(t *testing.T, by *User, input SpaceTaskInput) *SpaceTask {
	t.Helper()
	task, err := f.database.CreateSpaceTask(f.ctx, by.ID, f.space.ID, input)
	if err != nil {
		t.Fatalf("CreateSpaceTask() = %v", err)
	}
	return task
}

func (f rolesFixture) change(t *testing.T, by *User, task *SpaceTask, input SpaceTaskInput) *SpaceTask {
	t.Helper()
	out, err := f.database.UpdateSpaceTask(f.ctx, by.ID, f.space.ID, task.ID, input)
	if err != nil {
		t.Fatalf("UpdateSpaceTask() = %v", err)
	}
	return out
}

func (f rolesFixture) inbox(t *testing.T, of *User) []SpaceTaskInboxItem {
	t.Helper()
	items, err := f.database.SpaceTaskInbox(f.ctx, of.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func viewConfig(value string) *json.RawMessage {
	raw := json.RawMessage(value)
	return &raw
}

func TestAProjectIsSharedByTeamsAndCountsItsTasks(t *testing.T) {
	f := newRolesFixture(t, "projects")
	home := f.home(t)
	private := true
	secret, err := f.makeTeam(t, f.crew, SpaceTeamInput{Name: words("Secret"), Private: &private})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceProject(f.ctx, f.rest.ID, f.space.ID, SpaceProjectInput{Name: words("Launch"), TeamIDs: &[]string{secret.ID}}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project was given to a team its maker can't see: %v", err)
	}
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{
		Name: words("Launch"), TeamIDs: &[]string{home.ID, secret.ID}, LeadUserID: &f.rest.ID, TargetOn: words("2027-03-01"),
		RepositoryURL: words("https://github.com/misty-org/launch.git"), RepositoryDefaultBranch: words("main"),
		Milestones: &[]SpaceProjectMilestone{{Name: "Alpha"}, {Name: "Beta", TargetOn: "2027-02-01"}},
	})
	if err != nil || project.Status != "backlog" || len(project.TeamIDs) != 2 || len(project.Milestones) != 2 || project.Milestones[1].TargetOn != "2027-02-01" || project.RepositoryURL != "https://github.com/misty-org/launch.git" || project.RepositoryDefaultBranch != "main" {
		t.Fatalf("CreateSpaceProject() = %#v, %v", project, err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.crew.ID, f.space.ID, project.ID, SpaceProjectInput{RepositoryURL: words("https://ana:secret@github.com/misty-org/launch.git")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project accepted a repository URL with credentials: %v", err)
	}
	seen, err := f.database.SpaceProjects(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || len(seen) != 1 || len(seen[0].TeamIDs) != 1 || seen[0].TeamIDs[0] != home.ID || !seen[0].CanManage {
		t.Fatalf("what someone outside the private team sees of the project = %#v, %v", seen, err)
	}
	first := f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Paint"), ProjectID: &project.ID, MilestoneID: &project.Milestones[0].ID, Estimate: json.RawMessage("3")})
	if first.ProjectID != project.ID || first.MilestoneID != project.Milestones[0].ID || first.Estimate == nil || *first.Estimate != 3 {
		t.Fatalf("a task in a project = %#v", first)
	}
	hidden := f.task(t, f.crew, SpaceTaskInput{TeamID: &secret.ID, Title: words("Sand"), ProjectID: &project.ID, Status: words("in_progress")})
	f.change(t, f.crew, first, SpaceTaskInput{Status: words("done"), Estimate: json.RawMessage("null")})
	detail, err := f.database.SpaceProjectDetail(f.ctx, f.crew.ID, f.space.ID, project.ID)
	if err != nil || detail.Project.TaskCount != 2 || detail.Project.DoneCount != 1 || detail.Project.StartedCount != 1 {
		t.Fatalf("SpaceProjectDetail() = %#v, %v", detail, err)
	}
	if _, err := f.database.UpdateSpaceTask(f.ctx, f.crew.ID, f.space.ID, hidden.ID, SpaceTaskInput{MilestoneID: words("milestone_none")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a task took a milestone that isn't its project's: %v", err)
	}
	// Someone who doesn't see the private team can't take the project from it.
	changed, err := f.database.UpdateSpaceProject(f.ctx, f.rest.ID, f.space.ID, project.ID, SpaceProjectInput{TeamIDs: &[]string{home.ID}, Status: words("in_progress")})
	if err != nil || changed.StartOn == "" || changed.Revision != project.Revision+1 {
		t.Fatalf("UpdateSpaceProject() = %#v, %v", changed, err)
	}
	if again, err := f.database.SpaceProjectDetail(f.ctx, f.crew.ID, f.space.ID, project.ID); err != nil || len(again.Project.TeamIDs) != 2 {
		t.Fatalf("a team nobody named lost the project: %#v, %v", again, err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.crew.ID, f.space.ID, project.ID, SpaceProjectInput{TeamIDs: &[]string{home.ID}}); err != nil {
		t.Fatal(err)
	}
	if left, err := f.database.SpaceTaskDetail(f.ctx, f.crew.ID, f.space.ID, hidden.ID); err != nil || left.Task.ProjectID != "" {
		t.Fatalf("a team that left the project kept its task in it: %#v, %v", left, err)
	}
	if _, err := f.database.UpdateSpaceProject(f.ctx, f.crew.ID, f.space.ID, project.ID, SpaceProjectInput{StartOn: words("2027-04-01")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a project ended before it began: %v", err)
	}
	if err := f.database.DeleteSpaceProject(f.ctx, f.owner.ID, f.space.ID, project.ID); err != nil {
		t.Fatal(err)
	}
	if left, err := f.database.SpaceTaskDetail(f.ctx, f.crew.ID, f.space.ID, first.ID); err != nil || left.Task.ProjectID != "" || left.Task.MilestoneID != "" {
		t.Fatalf("deleting a project took its task or left it pointing there: %#v, %v", left, err)
	}
}

func TestAProjectUpdateSetsItsHealthAndTellsItsPeople(t *testing.T) {
	f := newRolesFixture(t, "project-updates")
	home := f.home(t)
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{
		Name: words("Launch"), TeamIDs: &[]string{home.ID}, LeadUserID: &f.crew.ID, MemberIDs: &[]string{f.rest.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.inbox(t, f.crew); len(got) != 1 || got[0].Kind != "project_lead" || got[0].ProjectID != project.ID {
		t.Fatalf("the new lead's inbox = %#v", got)
	}
	update, err := f.database.CreateSpaceProjectUpdate(f.ctx, f.crew.ID, f.space.ID, project.ID, SpaceProjectUpdateInput{Health: words("at_risk"), Body: words("The mast is late")})
	if err != nil || !update.CanEdit {
		t.Fatalf("CreateSpaceProjectUpdate() = %#v, %v", update, err)
	}
	if got := f.inbox(t, f.rest); len(got) != 1 || got[0].Kind != "project_update" || got[0].ActorUserID != f.crew.ID {
		t.Fatalf("a member's inbox = %#v", got)
	}
	seen, err := f.database.SpaceProjects(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || seen[0].Health != "at_risk" || seen[0].HealthAt == nil {
		t.Fatalf("the project's health = %#v, %v", seen, err)
	}
	if _, err := f.database.UpdateSpaceProjectUpdate(f.ctx, f.rest.ID, f.space.ID, update.ID, SpaceProjectUpdateInput{Health: words("on_track")}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone rewrote another person's update: %v", err)
	}
	if err := f.database.DeleteSpaceProjectUpdate(f.ctx, f.rest.ID, f.space.ID, update.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone deleted another person's update: %v", err)
	}
	link, err := f.database.CreateSpaceTaskResource(f.ctx, f.rest.ID, f.space.ID, SpaceTaskResourceInput{ProjectID: project.ID, URL: "https://example.com/plan", Title: "Plan"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceTaskResource(f.ctx, f.rest.ID, f.space.ID, SpaceTaskResourceInput{URL: "javascript:alert(1)"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a script was pinned: %v", err)
	}
	if detail, err := f.database.SpaceProjectDetail(f.ctx, f.rest.ID, f.space.ID, project.ID); err != nil || len(detail.Resources) != 1 || detail.Resources[0].ID != link.ID || len(detail.Updates) != 1 {
		t.Fatalf("SpaceProjectDetail() = %#v, %v", detail, err)
	}
	if err := f.database.DeleteSpaceTaskResource(f.ctx, f.crew.ID, f.space.ID, link.ID); err != nil {
		t.Fatal(err)
	}
}

func TestTheInboxHoldsOneLineForEachTask(t *testing.T) {
	f := newRolesFixture(t, "task-inbox")
	home := f.home(t)
	task := f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Paint"), AssigneeUserID: &f.rest.ID})
	got := f.inbox(t, f.rest)
	if len(got) != 1 || got[0].Kind != "assigned" || got[0].Task == nil || got[0].Task.Key != task.Key || got[0].ActorUserID != f.crew.ID || got[0].News != 1 {
		t.Fatalf("after being given a task: %#v", got)
	}
	if mine := f.inbox(t, f.crew); len(mine) != 0 {
		t.Fatalf("someone heard of what they did themselves: %#v", mine)
	}
	// A change of status is smaller news than being given the task, so it doesn't take its place.
	f.change(t, f.crew, task, SpaceTaskInput{Status: words("in_progress")})
	if got = f.inbox(t, f.rest); len(got) != 1 || got[0].Kind != "assigned" || got[0].News != 2 {
		t.Fatalf("after a change of status: %#v", got)
	}
	read := true
	if err := f.database.UpdateSpaceTaskInboxItem(f.ctx, f.rest.ID, f.space.ID, got[0].ID, SpaceTaskInboxInput{Read: &read}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateSpaceTaskInboxItem(f.ctx, f.crew.ID, f.space.ID, got[0].ID, SpaceTaskInboxInput{Read: &read}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone changed another person's inbox: %v", err)
	}
	comment, err := f.database.CreateSpaceTaskComment(f.ctx, f.rest.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: "Which color, @" + f.owner.Username + "?"})
	if err != nil {
		t.Fatal(err)
	}
	if owner := f.inbox(t, f.owner); len(owner) != 1 || owner[0].Kind != "mention" {
		t.Fatalf("whoever a comment names: %#v", owner)
	}
	if creator := f.inbox(t, f.crew); len(creator) != 1 || creator[0].Kind != "comment" {
		t.Fatalf("whoever made the task: %#v", creator)
	}
	reply, err := f.database.CreateSpaceTaskComment(f.ctx, f.owner.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: "Blue", ParentID: comment.ID})
	if err != nil || reply.ParentID != comment.ID {
		t.Fatalf("a reply = %#v, %v", reply, err)
	}
	if nested, err := f.database.CreateSpaceTaskComment(f.ctx, f.crew.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: "Sure", ParentID: reply.ID}); err != nil || nested.ParentID != comment.ID {
		t.Fatalf("an answer to a reply left the thread: %#v, %v", nested, err)
	}
	if got = f.inbox(t, f.rest); len(got) != 1 || got[0].Kind != "comment" || got[0].ReadAt != nil || got[0].News != 2 {
		t.Fatalf("after two replies: %#v", got)
	}
	if _, err := f.database.SubscribeToSpaceTask(f.ctx, f.crew.ID, f.space.ID, task.ID, "", false); err != nil {
		t.Fatal(err)
	}
	if err := f.database.ClearSpaceTaskInbox(f.ctx, f.crew.ID, f.space.ID, true); err != nil {
		t.Fatal(err)
	}
	f.change(t, f.rest, task, SpaceTaskInput{Status: words("done")})
	if quiet := f.inbox(t, f.crew); len(quiet) != 0 {
		t.Fatalf("someone who stopped listening heard more: %#v", quiet)
	}
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := f.database.RemindOfSpaceTask(f.ctx, f.crew.ID, f.space.ID, task.ID, later); err != nil {
		t.Fatal(err)
	}
	if waiting := f.inbox(t, f.crew); len(waiting) != 1 || waiting[0].Kind != "reminder" || waiting[0].SnoozedUntil == nil || !waiting[0].SnoozedUntil.Equal(later) {
		t.Fatalf("a reminder = %#v", waiting)
	}
	if err := f.database.ClearSpaceTaskInbox(f.ctx, f.crew.ID, f.space.ID, true); err != nil || len(f.inbox(t, f.crew)) != 1 {
		t.Fatalf("clearing the inbox took what waits for later: %v", err)
	}
	if err := f.database.UpdateSpaceTaskInboxItem(f.ctx, f.crew.ID, f.space.ID, f.inbox(t, f.crew)[0].ID, SpaceTaskInboxInput{SnoozedUntil: json.RawMessage("null")}); err != nil {
		t.Fatal(err)
	}
	if back := f.inbox(t, f.crew); back[0].SnoozedUntil != nil {
		t.Fatalf("a snoozed line didn't come back: %#v", back)
	}
}

func TestADeletedInboxItemComesBack(t *testing.T) {
	f := newRolesFixture(t, "task-inbox-undo")
	home := f.home(t)
	task := f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Paint")})
	say := func(body string) {
		t.Helper()
		if _, err := f.database.CreateSpaceTaskComment(f.ctx, f.rest.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	say("Which color?")
	item := f.inbox(t, f.crew)[0]
	if err := f.database.DeleteSpaceTaskInboxItem(f.ctx, f.crew.ID, f.space.ID, item.ID); err != nil || len(f.inbox(t, f.crew)) != 0 {
		t.Fatalf("a deleted item stayed: %v", err)
	}
	if err := f.database.UpdateSpaceTaskInboxItem(f.ctx, f.crew.ID, f.space.ID, item.ID, SpaceTaskInboxInput{Read: new(true)}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a deleted item was changed: %v", err)
	}
	if err := f.database.RestoreSpaceTaskInbox(f.ctx, f.rest.ID, f.space.ID, []string{item.ID}); err != nil || len(f.inbox(t, f.crew)) != 0 {
		t.Fatalf("someone put back what another person deleted: %v", err)
	}
	if err := f.database.RestoreSpaceTaskInbox(f.ctx, f.crew.ID, f.space.ID, []string{item.ID}); err != nil {
		t.Fatal(err)
	}
	if back := f.inbox(t, f.crew); len(back) != 1 || back[0].ID != item.ID || back[0].ReadAt != nil || !back[0].At.Equal(item.At) {
		t.Fatalf("it came back as %#v", back)
	}
	if err := f.database.ClearSpaceTaskInbox(f.ctx, f.crew.ID, f.space.ID, true); err != nil {
		t.Fatal(err)
	}
	say("Blue?")
	if fresh := f.inbox(t, f.crew); len(fresh) != 1 || fresh[0].News != 1 {
		t.Fatalf("news after deleting counts what was deleted: %#v", fresh)
	}
}

func TestACommentIsAnsweredAndResolved(t *testing.T) {
	f := newRolesFixture(t, "task-threads")
	home := f.home(t)
	task := f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Paint")})
	comment, err := f.database.CreateSpaceTaskComment(f.ctx, f.rest.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: "Which color?"})
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range []*User{f.crew, f.owner} {
		if comment, err = f.database.ReactToSpaceTaskComment(f.ctx, person.ID, f.space.ID, comment.ID, SpaceTaskReactionInput{Emoji: "🎉", On: true}); err != nil {
			t.Fatal(err)
		}
	}
	if len(comment.Reactions) != 1 || len(comment.Reactions[0].UserIDs) != 2 || comment.CanEdit {
		t.Fatalf("reactions = %#v", comment)
	}
	if got := f.inbox(t, f.rest); len(got) != 1 || got[0].Kind != "reaction" {
		t.Fatalf("whoever wrote the comment: %#v", got)
	}
	resolved := true
	if comment, err = f.database.UpdateSpaceTaskComment(f.ctx, f.crew.ID, f.space.ID, comment.ID, SpaceTaskCommentInput{Resolved: &resolved}); err != nil ||
		comment.ResolvedAt == nil || comment.ResolvedByUserID != f.crew.ID || comment.Body != "Which color?" {
		t.Fatalf("a resolved thread = %#v, %v", comment, err)
	}
	if _, err := f.database.UpdateSpaceTaskComment(f.ctx, f.crew.ID, f.space.ID, comment.ID, SpaceTaskCommentInput{Body: "Mine"}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone rewrote another person's comment: %v", err)
	}
}

func TestATeamLooksFirstAtWhatOthersAskOfIt(t *testing.T) {
	f := newRolesFixture(t, "triage")
	team, err := f.makeTeam(t, f.crew, teamNamed("Support"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpdateSpaceTask(f.ctx, f.crew.ID, f.space.ID, f.task(t, f.crew, SpaceTaskInput{TeamID: &team.ID, Title: words("Own")}).ID,
		SpaceTaskInput{Status: words("triage")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a task went to a triage that is off: %v", err)
	}
	on, off := true, false
	if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.rest.ID, f.space.ID, team.ID, SpaceTeamSetupInput{Triage: &on}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone outside a team changed how it works: %v", err)
	}
	if setup, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.crew.ID, f.space.ID, team.ID, SpaceTeamSetupInput{Triage: &on}); err != nil || !setup.Triage {
		t.Fatalf("UpdateSpaceTeamSetup() = %#v, %v", setup, err)
	}
	asked := f.task(t, f.rest, SpaceTaskInput{TeamID: &team.ID, Title: words("Please")})
	own := f.task(t, f.crew, SpaceTaskInput{TeamID: &team.ID, Title: words("Ours")})
	if asked.Status != "triage" || own.Status != "todo" {
		t.Fatalf("asked %q, own %q", asked.Status, own.Status)
	}
	duplicate, err := f.database.AddSpaceTaskRelation(f.ctx, f.crew.ID, f.space.ID, asked.ID, SpaceTaskRelationInput{TaskID: own.ID, Kind: "duplicate"})
	if err != nil || duplicate.Status != "canceled" {
		t.Fatalf("a duplicate = %#v, %v", duplicate, err)
	}
	waiting := f.task(t, f.rest, SpaceTaskInput{TeamID: &team.ID, Title: words("Another")})
	if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.crew.ID, f.space.ID, team.ID, SpaceTeamSetupInput{Triage: &off}); err != nil {
		t.Fatal(err)
	}
	if detail, err := f.database.SpaceTaskDetail(f.ctx, f.crew.ID, f.space.ID, waiting.ID); err != nil || detail.Task.Status != "backlog" {
		t.Fatalf("a task stayed where nobody looks: %#v, %v", detail, err)
	}
}

func TestCyclesTurnAndCarryOpenTasksOn(t *testing.T) {
	f := newRolesFixture(t, "cycles")
	team, err := f.makeTeam(t, f.crew, teamNamed("Crew"))
	if err != nil {
		t.Fatal(err)
	}
	weeks, weekday := 2, int(time.Now().UTC().Weekday())
	if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.crew.ID, f.space.ID, team.ID, SpaceTeamSetupInput{CycleWeeks: &weeks, CycleWeekday: &weekday}); err != nil {
		t.Fatal(err)
	}
	cycles, err := f.database.SpaceTeamCycles(f.ctx, f.rest.ID, f.space.ID, "")
	today := time.Now().UTC().Format(time.DateOnly)
	if err != nil || len(cycles) != 3 || cycles[2].Number != 1 || cycles[2].StartsOn != today || cycles[1].StartsOn <= cycles[2].EndsOn {
		t.Fatalf("SpaceTeamCycles() = %#v, %v", cycles, err)
	}
	current, next := cycles[2], cycles[1]
	open := f.task(t, f.crew, SpaceTaskInput{TeamID: &team.ID, Title: words("Rig"), CycleID: &current.ID})
	done := f.task(t, f.crew, SpaceTaskInput{TeamID: &team.ID, Title: words("Sand"), CycleID: &current.ID, Status: words("done")})
	home := f.home(t)
	if _, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{TeamID: &home.ID, Title: words("Else"), CycleID: &current.ID}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a task took another team's cycle: %v", err)
	}
	if _, err := f.database.TurnTeamCycles(f.ctx, time.Now().AddDate(0, 0, 14)); err != nil {
		t.Fatal(err)
	}
	if cycles, err = f.database.SpaceTeamCycles(f.ctx, f.crew.ID, f.space.ID, ""); err != nil || len(cycles) != 4 || cycles[3].CompletedAt == nil || cycles[3].TaskCount != 2 || cycles[3].DoneCount != 1 {
		t.Fatalf("after two weeks: %#v, %v", cycles, err)
	}
	for task, want := range map[*SpaceTask]string{open: next.ID, done: current.ID} {
		detail, err := f.database.SpaceTaskDetail(f.ctx, f.crew.ID, f.space.ID, task.ID)
		if err != nil || detail.Task.CycleID != want {
			t.Fatalf("%s is in cycle %q: %v", task.Title, detail.Task.CycleID, err)
		}
	}
	if turned, err := f.database.TurnTeamCycles(f.ctx, time.Now().AddDate(0, 0, 14)); err != nil || turned != 0 {
		t.Fatalf("a second look turned %d cycles, %v", turned, err)
	}
	none := 0
	if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.crew.ID, f.space.ID, team.ID, SpaceTeamSetupInput{CycleWeeks: &none}); err != nil {
		t.Fatal(err)
	}
	for _, cycle := range must(f.database.SpaceTeamCycles(f.ctx, f.crew.ID, f.space.ID, "")) {
		if cycle.CompletedAt == nil {
			t.Fatalf("a cycle went on after they were turned off: %#v", cycle)
		}
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestAViewIsItsOwnersUntilTheyShareIt(t *testing.T) {
	f := newRolesFixture(t, "task-views")
	home := f.home(t)
	view, err := f.database.CreateSpaceTaskView(f.ctx, f.crew.ID, f.space.ID, SpaceTaskViewInput{Name: words("Urgent"), TeamID: home.ID, Config: viewConfig(`{"group":"status"}`)})
	if err != nil || view.Shared || view.Kind != "tasks" || !view.CanManage {
		t.Fatalf("CreateSpaceTaskView() = %#v, %v", view, err)
	}
	for _, bad := range []string{`[1]`, `null`, `"words"`} {
		if _, err := f.database.UpdateSpaceTaskView(f.ctx, f.crew.ID, f.space.ID, view.ID, SpaceTaskViewInput{Config: viewConfig(bad)}); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("a view kept %s: %v", bad, err)
		}
	}
	if seen := must(f.database.SpaceTaskViews(f.ctx, f.rest.ID, f.space.ID)); len(seen) != 0 {
		t.Fatalf("someone saw a view that isn't shared: %#v", seen)
	}
	shared := true
	if _, err := f.database.UpdateSpaceTaskView(f.ctx, f.crew.ID, f.space.ID, view.ID, SpaceTaskViewInput{Shared: &shared}); err != nil {
		t.Fatal(err)
	}
	if seen := must(f.database.SpaceTaskViews(f.ctx, f.rest.ID, f.space.ID)); len(seen) != 1 || seen[0].CanManage {
		t.Fatalf("a shared view = %#v", seen)
	}
	if err := f.database.DeleteSpaceTaskView(f.ctx, f.rest.ID, f.space.ID, view.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone deleted another person's view: %v", err)
	}
	wanted := []SpaceTaskFavorite{{Kind: "view", TargetID: view.ID}, {Kind: "team", TargetID: home.ID}}
	if err := f.database.SetSpaceTaskFavorites(f.ctx, f.rest.ID, f.space.ID, wanted); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SetSpaceTaskFavorites(f.ctx, f.rest.ID, f.space.ID, []SpaceTaskFavorite{{Kind: "secret", TargetID: "x"}}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unknown favorite was kept: %v", err)
	}
	if got := must(f.database.SpaceTaskFavorites(f.ctx, f.rest.ID, f.space.ID)); len(got) != 2 || got[0] != wanted[0] || got[1] != wanted[1] {
		t.Fatalf("favorites = %#v", got)
	}
	if got := must(f.database.SpaceTaskFavorites(f.ctx, f.crew.ID, f.space.ID)); len(got) != 0 {
		t.Fatalf("someone else's favorites = %#v", got)
	}
}

func TestNewsOfTasksReachesOnlyThoseItIsFor(t *testing.T) {
	f := newRolesFixture(t, "task-events")
	home := f.home(t)
	private := true
	secret, err := f.makeTeam(t, f.crew, SpaceTeamInput{Name: words("Secret"), Private: &private})
	if err != nil {
		t.Fatal(err)
	}
	must(f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Hidden"), TeamIDs: &[]string{secret.ID}}))
	must(f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Open"), TeamIDs: &[]string{home.ID}}))
	must(f.database.CreateSpaceTaskView(f.ctx, f.crew.ID, f.space.ID, SpaceTaskViewInput{Name: words("Mine")}))
	must(f.database.CreateSpaceTaskResource(f.ctx, f.crew.ID, f.space.ID, SpaceTaskResourceInput{TeamID: secret.ID, URL: "https://example.com"}))
	f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Paint"), AssigneeUserID: &f.rest.ID})
	for eventType, want := range map[string][2]int{
		"project.created": {2, 1}, "task_view.created": {1, 0}, "task_resource.created": {1, 0}, "task_inbox.changed": {0, 1}, "team.created": {2, 1},
	} {
		maker, other := eventsOfType(t, f.database, f.ctx, f.crew.ID, eventType), eventsOfType(t, f.database, f.ctx, f.rest.ID, eventType)
		if len(maker) != want[0] || len(other) != want[1] {
			t.Fatalf("%s reached its maker %d times and another member %d times, want %v", eventType, len(maker), len(other), want)
		}
	}
}
