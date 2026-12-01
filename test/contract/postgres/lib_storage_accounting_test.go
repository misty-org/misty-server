package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestLibANotesOldTextCountIsGivenBackOnItsNextEdit(t *testing.T) {
	fixture := newNoteFixture(t, "lib-note-bytes")
	exec(t, fixture.database, `INSERT INTO space_storage_contributions(id,space_id,user_id,source_kind,source_id,logical_bytes,state)
		VALUES('contribution_lib_note',$1,$2,'item_content',$3,500,'active')`, fixture.spaceID, fixture.creator, fixture.note.ID)
	exec(t, fixture.database, `INSERT INTO space_storage_usage(space_id,used_bytes) VALUES($1,500)
		ON CONFLICT(space_id) DO UPDATE SET used_bytes=space_storage_usage.used_bytes+500`, fixture.spaceID)
	before := count(t, fixture.database, `SELECT used_bytes FROM space_storage_usage WHERE space_id=$1`, fixture.spaceID)
	if _, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, fixture.member, fixture.note.ID, "Beta launch checklist", "- ship it"); err != nil {
		t.Fatal(err)
	}
	if state := text(t, fixture.database, `SELECT state FROM space_storage_contributions WHERE id='contribution_lib_note'`); state != "released" {
		t.Fatalf("the note's old count = %s, want released", state)
	}
	if after := count(t, fixture.database, `SELECT used_bytes FROM space_storage_usage WHERE space_id=$1`, fixture.spaceID); after != before-500 {
		t.Fatalf("used = %d, want %d", after, before-500)
	}
	if _, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, fixture.member, fixture.note.ID, "Beta launch checklist", "- ship it twice"); err != nil {
		t.Fatal(err)
	}
	if after := count(t, fixture.database, `SELECT used_bytes FROM space_storage_usage WHERE space_id=$1`, fixture.spaceID); after != before-500 {
		t.Fatalf("a second edit moved used again: %d", after)
	}
}

func TestLibOwnersWithASharedSpaceAllowanceShareUpToIt(t *testing.T) {
	f := newChannelsFixture(t, "lib-shared-allowance")
	one := int64(1)
	if err := f.database.SetAccountLimits(f.ctx, f.owner.ID, AccountLimits{SharedSpaces: &one}); err != nil {
		t.Fatal(err)
	}
	first := createTestSpace(t, f.database, f.ctx, f.owner.ID, "First shared")
	second := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Second shared")
	if _, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, first.ID, f.stranger.Email); !errors.Is(err, ErrSpaceLimit) {
		t.Fatalf("sharing past the allowance while another Space is shared = %v", err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.rest.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, first.ID, f.stranger.Email)
	if err != nil {
		t.Fatalf("sharing the one allowed Space = %v", err)
	}
	if _, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, second.ID, f.crew.Email); !errors.Is(err, ErrSpaceLimit) {
		t.Fatalf("sharing a second Space while an invitation is out = %v", err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, f.stranger.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, first.ID, f.crew.Email); err != nil {
		t.Fatalf("inviting more people into the shared Space = %v", err)
	}
}

func TestLibPendingLibraryJobsCountOnlyUnfinishedWork(t *testing.T) {
	f := newUploadFixture(t, "lib_jobs")
	domain := text(t, f.database, `SELECT security_domain_id FROM spaces WHERE id=$1`, f.space.ID)
	for index, job := range []struct{ kind, state string }{
		{"scan", "queued"}, {"scan", "running"}, {"preview", "leased"}, {"preview", "completed"}, {"ocr", "dead"}, {"gc", "failed"},
	} {
		exec(t, f.database, `INSERT INTO library_processing_jobs(id,security_domain_id,space_id,job_kind,target_kind,target_id,state)
			VALUES($1,$2,$3,$4,'file',$1,$5)`, "job_lib_"+string(rune('a'+index)), domain, f.space.ID, job.kind, job.state)
	}
	jobs, err := f.database.PendingLibraryJobs(f.ctx)
	if err != nil || len(jobs) != 2 || jobs["scan"] != 2 || jobs["preview"] != 1 {
		t.Fatalf("PendingLibraryJobs() = %v, %v; want two scans and one preview", jobs, err)
	}
}
