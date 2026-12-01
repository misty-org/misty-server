package db

import (
	"context"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func acctNamedPeer(t *testing.T, database *Database, name string) *Database {
	t.Helper()
	peer := &Database{DSN: database.DSN + " application_name=" + name}
	t.Cleanup(peer.Stop)
	return peer
}

func acctEndListener(t *testing.T, database *Database, name string) {
	t.Helper()
	if ended := count(t, database, `SELECT count(*) FROM (SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
		WHERE datname=current_database() AND application_name=$1) ended`, name); ended != 1 {
		t.Fatalf("ended %d %s connections, want one", ended, name)
	}
}

func TestAcctAccountEventsResetWhenTheirListenerReconnects(t *testing.T) {
	database := openTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	peer := acctNamedPeer(t, database, "acct-account-events")
	events, stop, err := peer.SubscribeAccountEvents(ctx, "acct-account")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if event := <-events; event.Topic != "reset" {
		t.Fatalf("first event = %#v, want reset", event)
	}
	acctEndListener(t, database, "acct-account-events")
	select {
	case event := <-events:
		if event.Topic != "reset" || event.UserID != "" {
			t.Fatalf("event after the listener came back = %#v, want reset", event)
		}
	case <-ctx.Done():
		t.Fatal("subscribers were not told to reset after the listener reconnected")
	}
}

func TestAcctDeviceSignInWaitersWakeWhenTheirListenerReconnects(t *testing.T) {
	database := openTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	peer := acctNamedPeer(t, database, "acct-device-events")
	idHash, _ := startDeviceSignIn(t, database, "a waiting script")
	changes, stop, err := peer.WatchDeviceSignIn(ctx, idHash)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	acctEndListener(t, database, "acct-device-events")
	select {
	case <-changes:
	case <-ctx.Done():
		t.Fatal("a waiting device was not woken to look again after the listener reconnected")
	}
	request, found, err := database.DeviceSignInByID(ctx, idHash)
	if err != nil || !found || request.State != DeviceSignInPending {
		t.Fatalf("the request after the wake = %#v, %v, %v; want it still pending", request, found, err)
	}
}
