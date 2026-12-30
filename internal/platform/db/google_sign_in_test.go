package db_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestGoogleConcurrentProvisioning(t *testing.T) {
	database := testkit.OpenDatabase(t)
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user, err := database.GoogleUser("parallel@example.com", "parallel-subject")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- user.ID
		}()
	}
	wg.Wait()
	close(ids)
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if first != id {
			t.Fatal("multiple accounts")
		}
	}
	var count int
	err := database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT count(*) FROM users WHERE email='parallel@example.com'`).Scan(&count)
	})
	if err != nil || count != 1 {
		t.Fatalf("users=%d %v", count, err)
	}
}

func TestGoogleFlowExpiryAndSingleUse(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	user, err := database.GoogleUser("flow@example.com", "flow-subject")
	if err != nil {
		t.Fatal(err)
	}
	state, poll := security.HashToken("state"), security.HashToken("poll")
	flow := db.OAuthSignInFlow{Provider: "google", StateHash: state, PollHash: poll, Nonce: "nonce", Verifier: "verifier", ExpiresAt: time.Now().Add(time.Minute)}
	if err = database.CreateOAuthSignInFlow(ctx, flow); err != nil {
		t.Fatal(err)
	}
	if _, err = database.ConsumeOAuthSignInFlow(ctx, "google", state, ""); !errors.Is(err, db.ErrOAuthFlowInvalid) {
		t.Fatal("state redeemed session")
	}
	if value, err := database.ConsumeOAuthSignInFlow(ctx, "google", poll, ""); err != nil || value != nil {
		t.Fatalf("pending: %v %v", value, err)
	}
	if _, err = database.AdvanceOAuthSignInFlow(ctx, "google", state, "pending", "started"); err != nil {
		t.Fatal(err)
	}
	if _, err = database.AdvanceOAuthSignInFlow(ctx, "google", state, "pending", "started"); !errors.Is(err, db.ErrOAuthFlowInvalid) {
		t.Fatal("launch replay")
	}
	if _, err = database.AdvanceOAuthSignInFlow(ctx, "google", state, "started", "exchanging"); err != nil {
		t.Fatal(err)
	}
	completion := security.HashToken("ABCDEFGHJK")
	if err = database.FinishOAuthSignInFlow(ctx, "google", state, user.ID, "", completion, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if value, err := database.ConsumeOAuthSignInFlow(ctx, "google", poll, ""); !errors.Is(err, db.ErrOAuthFlowNeedsCode) || value != nil {
		t.Fatalf("redeemed without the browser's code: %v %v", value, err)
	}
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, err := database.ConsumeOAuthSignInFlow(ctx, "google", poll, completion)
			if err == nil && value != nil {
				winners.Add(1)
				if value.UserID != user.ID {
					t.Error("wrong user")
				}
			} else if !errors.Is(err, db.ErrOAuthFlowInvalid) {
				t.Errorf("unexpected result %v %v", value, err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("redemptions=%d", winners.Load())
	}
	flow.ExpiresAt = time.Now().Add(-time.Second)
	if err = database.CreateOAuthSignInFlow(ctx, flow); err != nil {
		t.Fatal(err)
	}
	if _, err = database.AdvanceOAuthSignInFlow(ctx, "google", state, "pending", "started"); !errors.Is(err, db.ErrOAuthFlowInvalid) {
		t.Fatal("expired flow launched")
	}
	if _, err = database.ConsumeOAuthSignInFlow(ctx, "google", poll, completion); !errors.Is(err, db.ErrOAuthFlowInvalid) {
		t.Fatal("expired flow redeemed")
	}
}

func TestGoogleCompletionCodeExpiresBeforeTheFlow(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	user, err := database.GoogleUser("late@example.com", "late-subject")
	if err != nil {
		t.Fatal(err)
	}
	state, poll, completion := security.HashToken("late-state"), security.HashToken("late-poll"), security.HashToken("ABCDEFGHJK")
	flow := db.OAuthSignInFlow{Provider: "google", StateHash: state, PollHash: poll, Nonce: "nonce", Verifier: "verifier", ExpiresAt: time.Now().Add(time.Hour)}
	if err = database.CreateOAuthSignInFlow(ctx, flow); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{"pending", "started"}, {"started", "exchanging"}} {
		if _, err = database.AdvanceOAuthSignInFlow(ctx, "google", state, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err = database.FinishOAuthSignInFlow(ctx, "google", state, user.ID, "", completion, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = database.ConsumeOAuthSignInFlow(ctx, "google", poll, completion); !errors.Is(err, db.ErrOAuthFlowInvalid) {
		t.Fatal("expired code redeemed")
	}
}

func TestGoogleReauthenticationProofs(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	user, err := database.GoogleUser("reauth@example.com", "reauth-subject")
	if err != nil {
		t.Fatal(err)
	}
	other, err := database.GoogleUser("other@example.com", "other-subject")
	if err != nil {
		t.Fatal(err)
	}
	if err = database.CreateGoogleReauthenticationToken(ctx, user.ID, security.HashToken("proof")); err != nil {
		t.Fatal(err)
	}
	if valid, err := database.VerifyAccountReauthentication(ctx, other.ID, "", "proof"); err != nil || valid {
		t.Fatal("proof used for another account")
	}
	if valid, err := database.VerifyAccountReauthentication(ctx, user.ID, "password", ""); err != nil || valid {
		t.Fatal("Google password accepted")
	}
	if valid, err := database.VerifyAccountReauthentication(ctx, user.ID, "", "proof"); err != nil || !valid {
		t.Fatalf("valid proof rejected: %v", err)
	}
	if valid, err := database.VerifyAccountReauthentication(ctx, user.ID, "", "proof"); err != nil || valid {
		t.Fatal("proof replay accepted")
	}
	if err = database.CreateGoogleReauthenticationToken(ctx, user.ID, security.HashToken("expired")); err != nil {
		t.Fatal(err)
	}
	if err = database.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE oauth_sign_in_flows SET expires_at=NOW()-INTERVAL '1 second' WHERE provider='google_proof'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if valid, err := database.VerifyAccountReauthentication(ctx, user.ID, "", "expired"); err != nil || valid {
		t.Fatal("expired proof accepted")
	}
}
