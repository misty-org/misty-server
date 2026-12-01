package db

import (
	"context"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func operatorEmails(accounts []OperatorAccount) []string {
	emails := []string{}
	for _, account := range accounts {
		emails = append(emails, account.Email)
	}
	return emails
}

func TestOperatorAccountListsShowLimitsUsageAndSuspension(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	if _, _, err := database.CreateOperatorAccount(ctx, "not-an-email", AccountLimits{}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("CreateOperatorAccount(no @) error = %v, want ErrSpaceInvalid", err)
	}
	ana, _, err := database.CreateOperatorAccount(ctx, "ana@cloud.example", AccountLimits{Spaces: limit(3), TasksPerSpace: limit(40)})
	if err != nil {
		t.Fatal(err)
	}
	ben, _, err := database.CreateOperatorAccount(ctx, "ben_100%@cloud.example", AccountLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateUserWithUsername("leaving_user", "leaving@cloud.example", "password123"); err != nil {
		t.Fatal(err)
	}
	leaving, _, err := database.GetUserByEmail("leaving@cloud.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BeginAccountDeletion(ctx, leaving.ID, "deletion_listed", security.HashToken("listed"), 0); err != nil {
		t.Fatal(err)
	}
	anchor := time.Now().Add(-40 * 24 * time.Hour).UTC()
	if err := database.SetAccountPeriodAnchor(ctx, ana.ID, &anchor); err != nil {
		t.Fatal(err)
	}
	deleteAt := time.Now().Add(72 * time.Hour)
	if _, err := database.CloseAccount(ctx, ana.ID, deleteAt); err != nil {
		t.Fatal(err)
	}
	if err := database.SuspendAccount(ctx, ben.ID); err != nil {
		t.Fatal(err)
	}
	account, err := database.OperatorAccountByID(ctx, ana.ID)
	if err != nil {
		t.Fatal(err)
	}
	if account.Email != "ana@cloud.example" || account.Owner || account.Suspended || account.Limits.Spaces == nil || *account.Limits.Spaces != 3 ||
		account.Limits.TasksPerSpace == nil || *account.Limits.TasksPerSpace != 40 || account.Limits.Devices != nil {
		t.Fatalf("OperatorAccountByID = %#v, want ana with her limits", account)
	}
	if account.DeleteAt == nil || account.PeriodAnchor == nil || account.Usage.StorageBytes == nil || *account.Usage.StorageBytes != 0 || !account.StorageKnown {
		t.Fatalf("account details = %#v, want a closing date, an anchor and zero storage", account)
	}
	if account.Usage.PeriodStart.After(time.Now()) || account.Usage.PeriodStart.Before(anchor) {
		t.Fatalf("period start = %v, want within the anchored period", account.Usage.PeriodStart)
	}
	if _, err := database.OperatorAccountByID(ctx, leaving.ID); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("OperatorAccountByID(deleting) error = %v, want ErrAccountNotFound", err)
	}
	everyone, err := database.OperatorAccounts(ctx, OperatorAccountSearch{Text: "cloud.example"}, 0)
	if err != nil || len(everyone) != 2 || everyone[0].Email != ben.Email {
		t.Fatalf("OperatorAccounts(text) = %v, %v; want ben then ana", operatorEmails(everyone), err)
	}
	if !everyone[0].Suspended || everyone[0].SuspendedAt == nil || everyone[0].Usage.StorageBytes != nil || everyone[0].StorageKnown {
		t.Fatalf("listed ben = %#v, want suspended and no storage measured", everyone[0])
	}
	literal, err := database.OperatorAccounts(ctx, OperatorAccountSearch{Text: "100%"}, 10)
	if err != nil || len(literal) != 1 || literal[0].ID != ben.ID {
		t.Fatalf("OperatorAccounts(100%%) = %v, %v; want the percent matched literally", operatorEmails(literal), err)
	}
	if wildcard, err := database.OperatorAccounts(ctx, OperatorAccountSearch{Text: "_"}, 10); err != nil || len(wildcard) != 1 || wildcard[0].ID != ben.ID {
		t.Fatalf("OperatorAccounts(_) = %v, %v; want the underscore matched literally", operatorEmails(wildcard), err)
	}
	exact, err := database.OperatorAccounts(ctx, OperatorAccountSearch{Text: "ben", Email: " ANA@cloud.example "}, 10)
	if err != nil || len(exact) != 1 || exact[0].ID != ana.ID {
		t.Fatalf("OperatorAccounts(email) = %v, %v; want only ana", operatorEmails(exact), err)
	}
	if one, err := database.OperatorAccounts(ctx, OperatorAccountSearch{}, 1); err != nil || len(one) != 1 {
		t.Fatalf("OperatorAccounts(limit 1) = %v, %v", operatorEmails(one), err)
	}
}

func TestAccountEventsReachOnlyTheirAccount(t *testing.T) {
	database := openTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, _, err := database.SubscribeAccountEvents(ctx, ""); err == nil {
		t.Fatal("subscribed with no account")
	}
	mine, stopMine, err := database.SubscribeAccountEvents(ctx, "account-a")
	if err != nil {
		t.Fatal(err)
	}
	theirs, stopTheirs, err := database.SubscribeAccountEvents(ctx, "account-b")
	if err != nil {
		t.Fatal(err)
	}
	defer stopTheirs()
	for _, ch := range []<-chan AccountEvent{mine, theirs} {
		if event := <-ch; event.Topic != "reset" {
			t.Fatalf("first event = %#v, want reset", event)
		}
	}
	exec(t, database, `SELECT pg_notify('misty_account_events','{"userId":"account-a","topic":"usage","id":"one"}')`)
	exec(t, database, `SELECT pg_notify('misty_account_events','{"topic":"usage"}')`)
	exec(t, database, `SELECT pg_notify('misty_account_events','not json')`)
	exec(t, database, `SELECT pg_notify('misty_account_events','{"userId":"account-b","topic":"runs","id":"two"}')`)
	select {
	case event := <-mine:
		if event.UserID != "account-a" || event.Topic != "usage" || event.ID != "one" {
			t.Fatalf("event = %#v, want account-a's usage", event)
		}
	case <-ctx.Done():
		t.Fatal("no event arrived")
	}
	select {
	case event := <-theirs:
		if event.UserID != "account-b" || event.ID != "two" {
			t.Fatalf("account-b got %#v, want only its own event", event)
		}
	case <-ctx.Done():
		t.Fatal("no event arrived for account-b")
	}
	if len(mine) != 0 {
		t.Fatalf("account-a got %d more events, want none", len(mine))
	}
	stopMine()
	exec(t, database, `SELECT pg_notify('misty_account_events','{"userId":"account-a","topic":"usage","id":"late"}')`)
	exec(t, database, `SELECT pg_notify('misty_account_events','{"userId":"account-b","topic":"runs","id":"three"}')`)
	<-theirs
	if len(mine) != 0 {
		t.Fatal("an unsubscribed channel still got events")
	}
}
