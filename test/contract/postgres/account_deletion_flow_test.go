package db

import (
	"context"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func processingRequest(t *testing.T, database *Database, ctx context.Context, requestID string) *AccountDeletionRequest {
	t.Helper()
	requests, err := database.ProcessingAccountDeletions(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for index := range requests {
		if requests[index].ID == requestID {
			return &requests[index]
		}
	}
	return nil
}

func TestAccountDeletionWaitsForSharedSpacesToChangeHands(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "deleting", 2)
	leaver, friend := people[0], people[1]
	studio := createTestSpace(t, database, ctx, leaver.ID, "Studio")
	join(t, database, ctx, leaver.ID, studio.ID, friend)
	blockers, err := database.AccountDeletionBlockers(ctx, leaver.ID)
	if err != nil || len(blockers) != 1 || blockers[0].SpaceID != studio.ID || blockers[0].MemberCount != 2 || blockers[0].Name != "Studio" {
		t.Fatalf("AccountDeletionBlockers = %#v, %v; want only the shared Studio", blockers, err)
	}
	if _, err := database.BeginAccountDeletion(ctx, leaver.ID, "", "hash", 0); !errors.Is(err, ErrAccountDeletionToken) {
		t.Fatalf("a request with no id error = %v, want ErrAccountDeletionToken", err)
	}
	if _, err := database.BeginAccountDeletion(ctx, leaver.ID, "deletion_blocked", security.HashToken("blocked"), 0); !errors.Is(err, ErrAccountDeletionBlocked) {
		t.Fatalf("deleting while owning a shared Space error = %v, want ErrAccountDeletionBlocked", err)
	}
	if err := database.RemoveSpaceMember(ctx, leaver.ID, studio.ID, friend.ID); err != nil {
		t.Fatal(err)
	}
	if blockers, err := database.AccountDeletionBlockers(ctx, leaver.ID); err != nil || len(blockers) != 0 {
		t.Fatalf("blockers after the Space emptied = %#v, %v; want none", blockers, err)
	}
	if err := database.CreateSession(security.HashToken("leaver-session"), leaver.ID, testkit.TestThumbprint); err != nil {
		t.Fatal(err)
	}
	request, err := database.BeginAccountDeletion(ctx, leaver.ID, "deletion_ok", security.HashToken("ok"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if request.Status != "processing" || request.PurgeAfter.Before(time.Now().Add(29*24*time.Hour)) {
		t.Fatalf("request = %#v, want processing with at least the 30-day hold", request)
	}
	if n := count(t, database, `SELECT count(*) FROM sessions WHERE user_id=$1`, leaver.ID); n != 0 {
		t.Fatalf("sessions after asking to delete = %d, want none", n)
	}
	if found, _, err := database.GetUserByEmail(leaver.Email); err != nil || found != nil {
		t.Fatalf("GetUserByEmail(deleting) = %#v, %v; want nobody", found, err)
	}
	if _, err := database.BeginAccountDeletion(ctx, leaver.ID, "deletion_again", security.HashToken("again"), 0); !errors.Is(err, ErrAccountDeletionBlocked) {
		t.Fatalf("asking twice error = %v, want ErrAccountDeletionBlocked", err)
	}
}

func TestAccountDeletionRevokesConnectionsThenAnonymizes(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "anonymize", 3)
	leaver, host, other := people[0], people[1], people[2]
	club := createTestSpace(t, database, ctx, host.ID, "Club")
	join(t, database, ctx, host.ID, club.ID, leaver)
	exec(t, database, `INSERT INTO cloud_connections(id,user_id,provider,name,account_id,credential_ciphertext,credential_nonce)
		VALUES('conn-1',$1,'drive','Drive','acct','\x01'::bytea,'\x02'::bytea)`, leaver.ID)
	exec(t, database, `INSERT INTO cloud_connections(id,user_id,provider,name,account_id,credential_ciphertext,credential_nonce)
		VALUES('conn-2',$1,'dropbox','Dropbox','acct','\x01'::bytea,'\x02'::bytea)`, other.ID)
	if _, err := database.BeginAccountDeletion(ctx, leaver.ID, "deletion_anon", security.HashToken("anon"), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	connections, err := database.AccountDeletionConnections(ctx, leaver.ID)
	if err != nil || len(connections) != 1 || connections[0].ID != "conn-1" || string(connections[0].CredentialCiphertext) != "\x01" {
		t.Fatalf("AccountDeletionConnections = %#v, %v; want only the leaver's Drive", connections, err)
	}
	if credentials, err := database.AccountDeletionProviderCredentials(ctx, leaver.ID); err != nil || len(credentials) != 0 {
		t.Fatalf("AccountDeletionProviderCredentials = %#v, %v; want none", credentials, err)
	}
	if err := database.RecordAccountDeletionFailure(ctx, "deletion_anon", " "); err != nil {
		t.Fatal(err)
	}
	if request := processingRequest(t, database, ctx, "deletion_anon"); request == nil || request.LastErrorCode != "cleanup_failed" {
		t.Fatalf("processing request = %#v, want cleanup_failed recorded", request)
	}
	if err := database.ScheduleAccountDeletion(ctx, "deletion_anon", map[string]string{"drive": "revoked"}); err != nil {
		t.Fatal(err)
	}
	if processingRequest(t, database, ctx, "deletion_anon") != nil {
		t.Fatal("a scheduled request is still processing")
	}
	if n := count(t, database, `SELECT count(*) FROM space_members WHERE space_id=$1 AND user_id=$2`, club.ID, leaver.ID); n != 0 {
		t.Fatal("the leaver is still a member of someone else's Space")
	}
	if left, err := database.AccountDeletionConnections(ctx, leaver.ID); err != nil || len(left) != 0 {
		t.Fatalf("connections after scheduling = %#v, %v; want none", left, err)
	}
	if theirs, err := database.AccountDeletionConnections(ctx, other.ID); err != nil || len(theirs) != 1 {
		t.Fatalf("someone else's connections = %#v, %v; want untouched", theirs, err)
	}
	if err := database.RecordAccountDeletionFailure(ctx, "deletion_anon", "late"); err != nil {
		t.Fatal(err)
	}
	if due, err := database.DueAccountDeletions(ctx, 10); err != nil || len(due) != 0 {
		t.Fatalf("due before the hold ends = %#v, %v; want none", due, err)
	}
	if err := database.CompleteAccountDeletion(ctx, "deletion_anon"); err == nil {
		t.Fatal("completed a deletion before its hold ended")
	}
	exec(t, database, `UPDATE account_deletion_requests SET purge_after=now()-interval '1 minute' WHERE id='deletion_anon'`)
	due, err := database.DueAccountDeletions(ctx, 500)
	if err != nil || len(due) != 1 || due[0].ProviderRevocationStatus["drive"] != "revoked" || due[0].LastErrorCode != "" {
		t.Fatalf("DueAccountDeletions = %#v, %v; want the request with its revocation status", due, err)
	}
	if err := database.CompleteAccountDeletion(ctx, "deletion_anon"); err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteAccountDeletion(ctx, "deletion_anon"); err == nil {
		t.Fatal("completed the same deletion twice")
	}
	if state := text(t, database, `SELECT lifecycle_state FROM users WHERE id=$1`, leaver.ID); state != "deleted" {
		t.Fatalf("lifecycle = %s, want deleted", state)
	}
	if n := count(t, database, `SELECT count(*) FROM users WHERE username=$1 OR lower(email)=$2`, leaver.Username, leaver.Email); n != 0 {
		t.Fatal("the deleted account kept its name or email")
	}
	if status := text(t, database, `SELECT status FROM account_deletion_requests WHERE id='deletion_anon'`); status != "completed" {
		t.Fatalf("request status = %s, want completed", status)
	}
}

func TestClosingAnAccountKeepsTheFirstDateAndHandsSpacesOn(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "closing", 3)
	closer, early, late := people[0], people[1], people[2]
	studio := createTestSpace(t, database, ctx, closer.ID, "Studio")
	join(t, database, ctx, closer.ID, studio.ID, early)
	join(t, database, ctx, closer.ID, studio.ID, late)
	first := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	held, err := database.CloseAccount(ctx, closer.ID, first)
	if err != nil || !held.Equal(first) {
		t.Fatalf("CloseAccount = %v, %v; want %v", held, err, first)
	}
	if again, err := database.CloseAccount(ctx, closer.ID, first.Add(48*time.Hour)); err != nil || !again.Equal(first) {
		t.Fatalf("closing again = %v, %v; want the first date kept", again, err)
	}
	anchor := time.Now().Add(-24 * time.Hour)
	if err := database.SetAccountPeriodAnchor(ctx, closer.ID, &anchor); err != nil {
		t.Fatal(err)
	}
	if err := database.SetAccountPeriodAnchor(ctx, "missing-account", nil); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("anchoring a missing account error = %v, want ErrAccountNotFound", err)
	}
	if started, err := database.BeginClosedAccountDeletion(ctx, closer.ID, "deletion_early", security.HashToken("early")); err != nil || started {
		t.Fatalf("starting before the date = %v, %v; want not started", started, err)
	}
	if started, err := database.BeginClosedAccountDeletion(ctx, early.ID, "deletion_open", security.HashToken("open")); err != nil || started {
		t.Fatalf("starting for an open account = %v, %v; want not started", started, err)
	}
	exec(t, database, `UPDATE account_controls SET delete_at=now()-interval '1 minute' WHERE user_id=$1`, closer.ID)
	if started, err := database.BeginClosedAccountDeletion(ctx, closer.ID, "deletion_due", security.HashToken("due")); err != nil || !started {
		t.Fatalf("starting when due = %v, %v; want started", started, err)
	}
	if owner := text(t, database, `SELECT owner_user_id FROM spaces WHERE id=$1`, studio.ID); owner != early.ID && owner != late.ID {
		t.Fatalf("Studio's owner = %s, want a remaining member", owner)
	}
	if n := count(t, database, `SELECT count(*) FROM space_members WHERE space_id=$1 AND role='owner'`, studio.ID); n != 1 {
		t.Fatalf("Studio has %d owners, want one", n)
	}
	if due, err := database.DueClosedAccounts(ctx, 0); err != nil || len(due) != 0 {
		t.Fatalf("DueClosedAccounts after starting = %v, %v; want none", due, err)
	}
	if _, err := database.CloseAccount(ctx, closer.ID, time.Now()); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("closing a deleting account error = %v, want ErrAccountNotFound", err)
	}
}
