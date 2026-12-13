package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/lib/pq"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func keyedSession(userID, sid string, key *testkit.ProofKey) NewSession {
	session := boundSession(userID, sid, "refresh-"+sid)
	session.JKT, session.Client, session.Name, session.Platform = key.Thumbprint(), SessionClientDesktop, "Misty on "+sid, "macos"
	return session
}

func outboxKinds(t *testing.T, database *Database, userID string) []string {
	t.Helper()
	kinds := []string{}
	err := database.WithRLSContext(context.Background(), ServiceRLSSettings(), func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT kind FROM email_outbox WHERE user_id=$1 ORDER BY created_at`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			if err := rows.Scan(&kind); err != nil {
				return err
			}
			kinds = append(kinds, kind)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return kinds
}

func TestANewDeviceIsAnnouncedOnce(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUserWithUsername("alerts_ada", "alerts_ada@example.com", "password-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	events, stop, err := database.SubscribeAccountEvents(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	<-events
	laptop, phone := testkit.NewProofKey(), testkit.NewProofKey()
	if err := database.CreateBoundSession(ctx, keyedSession(user.ID, "first", laptop), SignInAlerts{Email: true}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBoundSession(ctx, keyedSession(user.ID, "again", laptop), SignInAlerts{Email: true}); err != nil {
		t.Fatal(err)
	}
	if kinds := outboxKinds(t, database, user.ID); len(kinds) != 0 {
		t.Fatalf("the first device and a known one were announced: %v", kinds)
	}
	if err := database.CreateBoundSession(ctx, keyedSession(user.ID, "phone", phone), SignInAlerts{Email: true}); err != nil {
		t.Fatal(err)
	}
	if kinds := outboxKinds(t, database, user.ID); len(kinds) != 1 || kinds[0] != EmailNewSignIn {
		t.Fatalf("outbox = %v, want one new_sign_in", kinds)
	}
	select {
	case event := <-events:
		if event.Topic != AccountTopicNewSignIn || event.SessionID != security.SessionPublicID("phone") || event.Name != "Misty on phone" ||
			event.Platform != "macos" {
			t.Fatalf("event = %#v", event)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no new sign-in event")
	}
	outcome, err := database.RotateRefreshSession(ctx, security.HashToken("phone"), security.HashToken("stolen"), user.ID,
		phone.Thumbprint(), SignInAlerts{Email: true}, func(time.Time) (string, error) { return security.HashToken("x"), nil })
	if err != nil || outcome != RefreshReused {
		t.Fatalf("reuse = %v, %v", outcome, err)
	}
	if kinds := outboxKinds(t, database, user.ID); len(kinds) != 2 || kinds[1] != EmailSessionRevoked {
		t.Fatalf("outbox = %v, want a session_revoked notice", kinds)
	}
	select {
	case event := <-events:
		if event.Topic != AccountTopicSessionRevoked || event.SessionID != security.SessionPublicID("phone") {
			t.Fatalf("event = %#v", event)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no session revoked event")
	}
	due, err := database.ClaimDueEmails(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, email := range due {
		if email.Kind == EmailNewSignIn && (email.Detail.Name != "Misty on phone" || email.Detail.Platform != "macos" || email.Link != SessionsLink) {
			t.Fatalf("new sign-in email = %#v", email)
		}
	}
}

func TestDeletingASessionSignalsItsEnd(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUserWithUsername("signal_bo", "signal_bo@example.com", "password-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBoundSession(ctx, keyedSession(user.ID, "signal", testkit.NewProofKey()), SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	listener := pq.NewListener(database.GetDSN(), time.Second, time.Minute, nil)
	defer listener.Close()
	if err := listener.Listen("misty_space_control"); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteSession(security.HashToken("signal")); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case notification := <-listener.Notify:
			if notification == nil {
				continue
			}
			var signal map[string]string
			if json.Unmarshal([]byte(notification.Extra), &signal) == nil && signal["kind"] == CollabSignalSessionEnded &&
				signal["session_id"] == security.SessionPublicID("signal") {
				return
			}
		case <-deadline:
			t.Fatal("a deleted session was never signalled")
		}
	}
}

func TestASpaceThatRequiresASecondFactorHidesItsChannelsFromMembersWithout(t *testing.T) {
	f := newChannelsFixture(t, "second-factor-space")
	channel := f.channel(t, "plans")
	reads := func() bool {
		t.Helper()
		var reader bool
		err := f.database.WithRLSContext(f.ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
			return tx.QueryRow(`SELECT misty_can_read_space_conversation($1,$2)`, channel.ID, f.rest.ID).Scan(&reader)
		})
		if err != nil {
			t.Fatal(err)
		}
		return reader
	}
	if !reads() {
		t.Fatal("a member could not read an open channel")
	}
	service := func(query string, args ...any) {
		t.Helper()
		err := f.database.WithRLSContext(f.ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
			_, err := tx.Exec(query, args...)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	service(`UPDATE spaces SET require_second_factor=true WHERE id=$1`, f.space.ID)
	if reads() {
		t.Fatal("a member with no second factor read a Space that requires one")
	}
	service(`INSERT INTO account_second_factors(user_id,totp_sealed,confirmed_at) VALUES($1,'\x00',now())`, f.rest.ID)
	if !reads() {
		t.Fatal("a member with a second factor could not read the Space")
	}
}
