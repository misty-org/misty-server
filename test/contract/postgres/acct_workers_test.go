package db

import (
	"context"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func acctWake(t *testing.T, hints <-chan struct{}, what string) {
	t.Helper()
	select {
	case _, open := <-hints:
		if !open {
			t.Fatalf("%s: the subscription closed instead of waking", what)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the worker was never woken", what)
	}
}

func acctWorkerPeer(t *testing.T, database *Database) *Database {
	t.Helper()
	peer := &Database{DSN: database.DSN}
	t.Cleanup(peer.Stop)
	return peer
}

func TestAcctWorkerQueuesRefuseUnknownKindsAndEndedContexts(t *testing.T) {
	database := openTestDatabase(t)
	peer := acctWorkerPeer(t, database)
	for _, kind := range []string{"", "library-ai", "social"} {
		if hints, stop, err := peer.SubscribeWorkerEvents(context.Background(), kind); err == nil || hints != nil || stop != nil {
			t.Errorf("SubscribeWorkerEvents(%q) = %v, %v; want it refused", kind, hints, err)
		}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := peer.SubscribeWorkerEvents(ended, "account-deletion"); err == nil {
		t.Fatal("SubscribeWorkerEvents() with an ended context subscribed")
	}
}

func TestAcctClosingAndDeletingAccountsWakeTheDeletionWorker(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	peer := acctWorkerPeer(t, database)
	hints, stop, err := peer.SubscribeWorkerEvents(ctx, "account-deletion")
	if err != nil {
		t.Fatalf("SubscribeWorkerEvents() error = %v", err)
	}
	defer stop()
	closer, err := database.CreateUser("acct-worker-closer@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CloseAccount(ctx, closer.ID, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	acctWake(t, hints, "closing an account")
	acctLeaving(t, database, ctx, "acct-worker-leaver@example.com")
	acctWake(t, hints, "asking to delete an account")
}

func TestAcctStoppingTheDatabaseEndsAbuseBlockSubscriptions(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	peer := &Database{DSN: database.DSN}
	hints, stop, err := peer.SubscribeAbuseBlockEvents(ctx)
	if err != nil {
		peer.Stop()
		t.Fatalf("SubscribeAbuseBlockEvents() error = %v", err)
	}
	defer stop()
	if err := database.SaveAbuseBlock(ctx, AbuseBlock{Key: "acct-block", BlockedUntil: time.Now().Add(time.Hour), BlockSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	acctWake(t, hints, "saving an abuse block")
	peer.Stop()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-hints:
			if !open {
				return
			}
		case <-deadline:
			t.Fatal("stopping the database left its worker subscription open")
		}
	}
}

func TestAcctDeviceSignInWatchesAndPurgesNeedNoTuning(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	if changes, stop, err := database.WatchDeviceSignIn(ctx, ""); err == nil || changes != nil || stop != nil {
		t.Fatalf("WatchDeviceSignIn(\"\") = %v, %v; want it refused", changes, err)
	}
	idHash, _ := startDeviceSignIn(t, database, "an old script")
	fresh, _ := startDeviceSignIn(t, database, "a new script")
	exec(t, database, `UPDATE device_sign_in_requests SET created_at=now()-interval '20 minutes',expires_at=now()-interval '11 minutes' WHERE id_hash=$1`, idHash)
	if purged, err := database.PurgeExpiredDeviceSignIns(ctx, 0); err != nil || purged != 1 {
		t.Fatalf("PurgeExpiredDeviceSignIns(0) = %d, %v; want the expired request purged", purged, err)
	}
	if _, found, err := database.DeviceSignInByID(ctx, fresh); err != nil || !found {
		t.Fatalf("a live request was purged: %v, %v", found, err)
	}
}

func TestAcctAnUnusableEmailIsCancelledAndForgetsItsKey(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user := outboxAccount(t, database)
	issueWithEmail(t, database, user, EmailSetup, "misty_setup_unusable")
	due, err := database.ClaimDueEmails(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, email := range due {
		if email.Recipient == user.Email {
			id = email.ID
		}
	}
	if id == "" {
		t.Fatalf("the setup email was not claimed: %#v", due)
	}
	if err := database.CancelUnusableEmail(ctx, id); err != nil {
		t.Fatal(err)
	}
	rows := outboxRows(t, database, user.ID)
	if len(rows) != 1 || rows[0].state != "cancelled" || rows[0].reason != "unusable" || rows[0].secret {
		t.Fatalf("outbox after cancelling = %+v", rows)
	}
}

func TestAcctOpenServerAlertsListOldestFirst(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	exec(t, database, `INSERT INTO server_alerts(probe,title,detail,opened_at) VALUES
		('acct-disk','Disk filling','92% used',now()-interval '1 hour'),
		('acct-backup','Backups late','last one 2 days ago',now()-interval '2 hours')`)
	alerts, err := database.OpenServerAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	probes := []string{}
	for _, alert := range alerts {
		if alert.Probe == "acct-disk" || alert.Probe == "acct-backup" {
			probes = append(probes, alert.Probe)
		}
		if alert.Probe == "acct-disk" && (alert.Title != "Disk filling" || alert.Detail != "92% used" || alert.OpenedAt.IsZero()) {
			t.Fatalf("alert = %#v", alert)
		}
	}
	if !sameStrings(probes, []string{"acct-backup", "acct-disk"}) {
		t.Fatalf("alerts = %v, want the older one first", probes)
	}
}
