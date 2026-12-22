package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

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
