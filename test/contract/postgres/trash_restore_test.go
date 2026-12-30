package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentsOnlyRestoreWhatTheyPutInTheTrash(t *testing.T) {
	f := newRolesFixture(t, "trash-own")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_trash")
	f.botJob(t, f.crew, "bot_trash", "job_trash", nil)
	agent := WithRunAccess(f.ctx, NewRunAccess(f.botRun(t, f.crew, "bot_trash", "job_trash", nil)))
	for _, id := range []string{"mine", "theirs"} {
		if _, err := f.database.CreatePage(f.ctx, f.crew.ID, CreateOwnerPageInput{ID: "page_" + id, BotID: "bot_trash", Title: "Report", Body: "Words"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(f.database.TrashPage(f.ctx, f.crew.ID, "page_mine"),
		f.database.TrashPage(agent, f.crew.ID, "page_theirs")); err != nil {
		t.Fatal(err)
	}
	// Deleting what the person deleted already doesn't make it the agent's.
	if err := f.database.TrashPage(agent, f.crew.ID, "page_mine"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RestorePage(agent, f.crew.ID, "page_mine"); !errors.Is(err, ErrNotYoursToRestore) {
		t.Fatalf("an agent restores the person's page = %v", err)
	}
	if got, err := f.database.RestorePage(agent, f.crew.ID, "page_theirs"); err != nil || got.TrashedAt != nil {
		t.Fatalf("an agent takes its own page back = %+v, %v", got, err)
	}
	if got, err := f.database.RestorePage(f.ctx, f.crew.ID, "page_mine"); err != nil || got.TrashedAt != nil {
		t.Fatalf("the person restores a page = %+v, %v", got, err)
	}
}
