package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

func TestTaskNewsJoinsOneNoticeAndFollowsTheTask(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	notice, err := push.New(push.Tasks, push.Fields{})
	if err != nil {
		t.Fatal(err)
	}
	name := "Boat"
	project, err := f.database.CreateSpaceProject(ctx, f.user, f.space, db.SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO project_members(project_id,space_id,user_id,role) VALUES($1,$2,$3,'member')`, project.ID, f.space, f.ana)
	f.filter(t, f.android, db.PushFilter{Spaces: "mentions", Tasks: "aimed", Due: "off"})
	digest := func(session string) db.TasksPushDigest {
		t.Helper()
		got, err := f.database.TasksPushDigest(ctx, f.targets[session])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	title := "Paint the hull"
	task, err := f.database.CreateSpaceTask(ctx, f.ana, f.space, db.SpaceTaskInput{ProjectID: &project.ID, Title: &title, AssigneeUserID: &f.user})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.QueueTasksPush(ctx, f.user, notice); err != nil {
		t.Fatal(err)
	}
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 1 || android != 1 {
		t.Fatalf("%d and %d wait after a task was given", ios, android)
	}
	if got := digest(f.iphone); got.Assigned != 1 || got.Total() != 1 || got.Task != task.ID || got.Space != f.space {
		t.Fatalf("one task: %+v", got)
	}
	var username string
	f.scan(t, `SELECT username FROM users WHERE id=$1`, &username, f.user)
	for _, body := range []string{"Which color?", "@" + username + " blue?"} {
		comment, err := f.database.CreateSpaceTaskComment(ctx, f.ana, f.space, task.ID, db.SpaceTaskCommentInput{Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.database.QueueTaskCommentPush(ctx, f.space, comment, notice); err != nil {
			t.Fatal(err)
		}
	}
	if got := digest(f.iphone); got.Assigned != 1 || got.Comments != 1 || got.Mentions != 1 {
		t.Fatalf("a comment and a mention: %+v", got)
	}
	if got := digest(f.android); got.Comments != 0 || got.Mentions != 1 {
		t.Fatalf("only what is aimed at them: %+v", got)
	}
	if err := f.database.SeePush(ctx, f.user, f.iphone); err != nil {
		t.Fatal(err)
	}
	if got := digest(f.iphone); got.Total() != 0 {
		t.Fatalf("what was seen is still news: %+v", got)
	}
	nobody := ""
	if _, err := f.database.UpdateSpaceTask(ctx, f.ana, f.space, task.ID, db.SpaceTaskInput{AssigneeUserID: &nobody}); err != nil {
		t.Fatal(err)
	}
	if got := digest(f.android); got.Assigned != 0 {
		t.Fatalf("a task that was taken back is still news: %+v", got)
	}
}

func TestDueTasksAreToldOnceEachMorning(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	notice, err := push.New(push.Tasks, push.Fields{})
	if err != nil {
		t.Fatal(err)
	}
	f.filter(t, f.iphone, db.PushFilter{Spaces: "mentions", Due: "day_before", Timezone: "America/Los_Angeles"})
	f.filter(t, f.android, db.PushFilter{Spaces: "mentions", Due: "day", Timezone: "America/Los_Angeles"})
	f.exec(t, `UPDATE session_push_targets SET tasks_seen_at=now()-interval '3 days'`)
	zone, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	local := time.Now().In(zone)
	morning := time.Date(local.Year(), local.Month(), local.Day(), 9, 5, 0, 0, zone)
	name, title, tomorrow := "Boat", "Paint the hull", morning.AddDate(0, 0, 1).Format("2006-01-02")
	project, err := f.database.CreateSpaceProject(ctx, f.user, f.space, db.SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceTask(ctx, f.user, f.space, db.SpaceTaskInput{ProjectID: &project.ID, Title: &title, AssigneeUserID: &f.user, DueOn: &tomorrow}); err != nil {
		t.Fatal(err)
	}
	for _, at := range []struct {
		when time.Time
		told int
	}{{morning.Add(-6 * time.Hour), 0}, {morning, 1}, {morning.Add(time.Hour), 0}} {
		told, err := f.database.QueueDueTasksPush(ctx, at.when, notice)
		if err != nil || told != at.told {
			t.Fatalf("at %v %d were told: %v", at.when, told, err)
		}
	}
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 1 || android != 0 {
		t.Fatalf("%d and %d wait", ios, android)
	}
}
