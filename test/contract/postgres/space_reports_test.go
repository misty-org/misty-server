package db

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

type reportsFixture struct {
	database        *Database
	ctx             context.Context
	owner, ben, cat *User
	space           *Space
}

func newReportsFixture(t *testing.T) reportsFixture {
	t.Helper()
	f := reportsFixture{database: testkit.OpenDatabase(t), ctx: context.Background()}
	people := newPeople(t, f.database, "reports", 3)
	f.owner, f.ben, f.cat = people[0], people[1], people[2]
	f.space = createTestSpace(t, f.database, f.ctx, f.owner.ID, "Harbor")
	join(t, f.database, f.ctx, f.owner.ID, f.space.ID, f.ben)
	join(t, f.database, f.ctx, f.owner.ID, f.space.ID, f.cat)
	return f
}

func (f reportsFixture) report(t *testing.T, by, about *User) string {
	t.Helper()
	filed, created, err := f.database.CreateSpaceReport(f.ctx, by.ID, f.space.ID, NewSpaceReport{UserID: about.ID, Reason: "spam", Note: "by " + by.ID})
	if err != nil || !created {
		t.Fatalf("report = %+v %v %v", filed, created, err)
	}
	return filed.ID
}

func (f reportsFixture) deleteAccount(t *testing.T, user *User) {
	t.Helper()
	requestID := "deletion_" + uuid.NewString()
	if _, err := f.database.CloseAccount(f.ctx, user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	exec(t, f.database, `UPDATE account_controls SET delete_at=now()-interval '1 minute' WHERE user_id=$1`, user.ID)
	if started, err := f.database.BeginClosedAccountDeletion(f.ctx, user.ID, requestID); err != nil || !started {
		t.Fatalf("begin = %v %v", started, err)
	}
	if err := f.database.ScheduleAccountDeletion(f.ctx, requestID); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CompleteAccountDeletion(f.ctx, requestID); err != nil {
		t.Fatal(err)
	}
}

func TestDeletingAnAccountRemovesReportsAboutItAndItsNameFromTheOnesItMade(t *testing.T) {
	f := newReportsFixture(t)
	photo := createTestImage(t, f.database, f.ben.ID, f.space.ID, "photo.jpg", "d")
	said, _, err := f.database.TestingCreateSpaceMessageWithReferences(f.ctx, f.ben.ID, f.space.ID,
		[]MessageSpan{{Type: "text", Text: "look"}}, nil, []string{photo.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	aboutMessage, _, err := f.database.CreateSpaceReport(f.ctx, f.cat.ID, f.space.ID, NewSpaceReport{MessageID: said.ID, Reason: "sexual"})
	if err != nil {
		t.Fatal(err)
	}
	aboutBen, byBen := f.report(t, f.cat, f.ben), f.report(t, f.ben, f.cat)
	if n := count(t, f.database, `SELECT count(*) FROM space_report_files WHERE report_id=$1`, aboutMessage.ID); n != 1 {
		t.Fatalf("the report holds %d files, want 1", n)
	}
	if err := f.database.DeleteSpaceMessage(f.ctx, f.ben.ID, f.space.ID, said.ID); err != nil {
		t.Fatal(err)
	}
	state := `SELECT lifecycle_state FROM library_blobs WHERE sha256=repeat('d',64)`
	if got := text(t, f.database, state); got != "ready" {
		t.Fatalf("the reported file is %q after its message was deleted", got)
	}

	f.deleteAccount(t, f.ben)
	if n := count(t, f.database, `SELECT count(*) FROM space_reports WHERE id IN ($1,$2)`, aboutBen, aboutMessage.ID); n != 0 {
		t.Fatalf("%d reports about the deleted account are left", n)
	}
	if got := text(t, f.database, state); got == "ready" {
		t.Fatal("the reported file is still kept after its report was deleted")
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_reports WHERE id=$1 AND reporter_user_id IS NULL AND note=''`, byBen); n != 1 {
		t.Fatal("a report the deleted account made still names it, or is gone")
	}
	listed, err := f.database.OperatorReports(f.ctx, ReportQuery{SpaceID: f.space.ID})
	if err != nil || len(listed) != 1 || listed[0].Reporter != nil {
		t.Fatalf("operator sees %+v %v", listed, err)
	}
}

func TestDeletingAnAdminsAccountKeepsTheReportsTheySettled(t *testing.T) {
	f := newReportsFixture(t)
	id := f.report(t, f.cat, f.ben)
	if _, err := f.database.SettleSpaceReport(f.ctx, f.owner.ID, f.space.ID, id, "dismissed"); err != nil {
		t.Fatal(err)
	}
	f.deleteAccount(t, f.owner)
	if n := count(t, f.database, `SELECT count(*) FROM space_reports WHERE id=$1 AND status='dismissed' AND settled_by_user_id IS NULL`, id); n != 1 {
		t.Fatal("the settled report still names the deleted admin, or is gone")
	}
}

func TestReportsArePurgedAfterTheirRetention(t *testing.T) {
	f := newReportsFixture(t)
	fresh, settled, old := f.report(t, f.cat, f.ben), f.report(t, f.ben, f.cat), f.report(t, f.owner, f.ben)
	if _, err := f.database.SettleOperatorReport(f.ctx, settled, "actioned"); err != nil {
		t.Fatal(err)
	}
	age := func(id, column string, days int) {
		t.Helper()
		exec(t, f.database, `UPDATE space_reports SET `+column+`=now()-make_interval(days=>$2) WHERE id=$1`, id, days)
	}
	age(settled, "settled_at", 89)
	age(old, "created_at", 364)
	if n, err := f.database.PurgeExpiredReports(f.ctx, 100); err != nil || n != 0 {
		t.Fatalf("purged %d early, %v", n, err)
	}
	age(settled, "settled_at", 91)
	age(old, "created_at", 366)
	if n, err := f.database.PurgeExpiredReports(f.ctx, 1); err != nil || n != 1 {
		t.Fatalf("a batch of one purged %d, %v", n, err)
	}
	if n, err := f.database.PurgeExpiredReports(f.ctx, 100); err != nil || n != 1 {
		t.Fatalf("the rest purged %d, %v", n, err)
	}
	if left := text(t, f.database, `SELECT id FROM space_reports WHERE space_id=$1`, f.space.ID); left != fresh {
		t.Fatalf("left %q, want the open report", left)
	}
}

func TestReportsGoWithTheirSpace(t *testing.T) {
	f := newReportsFixture(t)
	f.report(t, f.cat, f.ben)
	exec(t, f.database, `UPDATE spaces SET lifecycle_state='pending_deletion',deletion_requested_at=now()-interval '31 days',permanent_delete_after=now()-interval '1 day' WHERE id=$1`, f.space.ID)
	if err := f.database.DeleteSpaceData(f.ctx, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_reports WHERE space_id=$1`, f.space.ID); n != 0 {
		t.Fatalf("%d reports outlived their Space", n)
	}
}

func TestTwoIdenticalReportsAtOnceMakeOne(t *testing.T) {
	f := newReportsFixture(t)
	type result struct {
		id      string
		created bool
		err     error
	}
	results := make(chan result, 6)
	for range cap(results) {
		go func() {
			filed, created, err := f.database.CreateSpaceReport(f.ctx, f.cat.ID, f.space.ID, NewSpaceReport{UserID: f.ben.ID, Reason: "spam"})
			if err != nil {
				results <- result{err: err}
				return
			}
			results <- result{id: filed.ID, created: created}
		}()
	}
	ids, made := map[string]bool{}, 0
	for range cap(results) {
		select {
		case got := <-results:
			if got.err != nil {
				t.Fatal(got.err)
			}
			ids[got.id] = true
			if got.created {
				made++
			}
		case <-time.After(30 * time.Second):
			t.Fatal("a report never finished")
		}
	}
	if len(ids) != 1 || made != 1 {
		t.Fatalf("%d reports, %d created, want one", len(ids), made)
	}
}
