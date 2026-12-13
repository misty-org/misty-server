package db

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func newRefreshSession(t *testing.T, username string) (*Database, string, string) {
	t.Helper()
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUserWithUsername(username, username+"@example.com", "password-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	sid := security.HashToken("sid-" + username)
	if err := database.CreateRefreshSession(context.Background(), sid, security.HashToken("old"), user.ID, testkit.TestThumbprint, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return database, sid, user.ID
}

func rotateWith(t *testing.T, database *Database, sid, from, to, userID, jkt string) RefreshOutcome {
	t.Helper()
	outcome, err := database.RotateRefreshSession(context.Background(), sid, security.HashToken(from), userID, jkt, SignInAlerts{},
		func(time.Time) (string, error) { return security.HashToken(to), nil })
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func rotate(t *testing.T, database *Database, sid, from, to, userID string) bool {
	t.Helper()
	return rotateWith(t, database, sid, from, to, userID, testkit.TestThumbprint) == RefreshRotated
}

func TestRefreshRotationRevokesFamilyOnReplay(t *testing.T) {
	database, sid, userID := newRefreshSession(t, "refresh_ada")
	if !rotate(t, database, sid, "old", "new", userID) {
		t.Fatal("first rotation rejected")
	}
	if !rotate(t, database, sid, "new", "next", userID) {
		t.Fatal("second rotation rejected")
	}
	if outcome := rotateWith(t, database, sid, "old", "replay", userID, testkit.TestThumbprint); outcome != RefreshReused {
		t.Fatalf("replay = %v, want reused", outcome)
	}
	if outcome := rotateWith(t, database, sid, "next", "after", userID, testkit.TestThumbprint); outcome != RefreshUnknown {
		t.Fatalf("revoked family = %v, want unknown", outcome)
	}
}

func TestRefreshNeedsTheSessionsKey(t *testing.T) {
	database, sid, userID := newRefreshSession(t, "refresh_key")
	if outcome := rotateWith(t, database, sid, "old", "stolen", userID, testkit.NewProofKey().Thumbprint()); outcome != RefreshUnknown {
		t.Fatalf("another key = %v, want unknown", outcome)
	}
	if !rotate(t, database, sid, "old", "new", userID) {
		t.Fatal("a refused key ended the session")
	}
}

func TestRefreshEndsAnIdleOrOldSession(t *testing.T) {
	database := testkit.OpenDatabase(t)
	for _, column := range []string{"last_used_at", "expires_at"} {
		user, err := database.CreateUserWithUsername("refresh_"+column, "refresh_"+column+"@example.com", "password-long-enough")
		if err != nil {
			t.Fatal(err)
		}
		userID, sid := user.ID, security.HashToken("sid-"+column)
		if err := database.CreateRefreshSession(context.Background(), sid, security.HashToken("old"), userID, testkit.TestThumbprint, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		age := time.Now().Add(-31 * 24 * time.Hour)
		if column == "expires_at" {
			age = time.Now().Add(-time.Minute)
		}
		err = database.WithRLSContext(context.Background(), ServiceRLSSettings(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE sessions SET `+column+`=$2 WHERE token_hash=$1`, sid, age)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if outcome := rotateWith(t, database, sid, "old", "new", userID, testkit.TestThumbprint); outcome != RefreshExpired {
			t.Fatalf("%s: outcome = %v, want expired", column, outcome)
		}
		if outcome := rotateWith(t, database, sid, "old", "new", userID, testkit.TestThumbprint); outcome != RefreshUnknown {
			t.Fatalf("%s: the session was not removed: %v", column, outcome)
		}
	}
}

func TestRefreshRotationAcceptsRetryAfterLostResponse(t *testing.T) {
	database, sid, userID := newRefreshSession(t, "refresh_retry")
	if !rotate(t, database, sid, "old", "lost", userID) {
		t.Fatal("first rotation rejected")
	}
	if !rotate(t, database, sid, "old", "retry", userID) {
		t.Fatal("retry within the grace window rejected")
	}
	if !rotate(t, database, sid, "retry", "next", userID) {
		t.Fatal("token issued by the retry rejected")
	}
}

func TestRefreshRotationGraceExpires(t *testing.T) {
	database, sid, userID := newRefreshSession(t, "refresh_grace")
	if !rotate(t, database, sid, "old", "new", userID) {
		t.Fatal("first rotation rejected")
	}
	err := database.WithRLSContext(context.Background(), ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE sessions SET refresh_rotated_at=$2 WHERE token_hash=$1`,
			sid, time.Now().Add(-RefreshRotationGrace-time.Minute))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if rotate(t, database, sid, "old", "late", userID) {
		t.Fatal("reuse after the grace window accepted")
	}
	if rotate(t, database, sid, "new", "next", userID) {
		t.Fatal("late reuse did not revoke the family")
	}
}

func TestConcurrentRefreshWithOneTokenDoesNotRevokeSession(t *testing.T) {
	database, sid, userID := newRefreshSession(t, "refresh_race")
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for _, next := range []string{"next-a", "next-b"} {
		wg.Add(1)
		go func(next string) {
			defer wg.Done()
			outcome, err := database.RotateRefreshSession(context.Background(), sid, security.HashToken("old"), userID,
				testkit.TestThumbprint, SignInAlerts{}, func(time.Time) (string, error) { return security.HashToken(next), nil })
			if err != nil {
				t.Error(err)
			}
			results <- outcome == RefreshRotated
		}(next)
	}
	wg.Wait()
	close(results)
	for ok := range results {
		if !ok {
			t.Fatal("a concurrent refresh inside the grace window revoked the session")
		}
	}
}
