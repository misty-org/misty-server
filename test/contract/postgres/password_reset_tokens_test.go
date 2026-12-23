package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"

	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
	"golang.org/x/crypto/bcrypt"
)

func TestPasswordResetGrantLifecycle(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()

	user, err := database.CreateUser("reset-repo@example.com", "old-password")
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}

	tokenHash := security.HashToken("reset-token")
	if err := database.GrantPasswordReset(ctx, user.ID, tokenHash, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("GrantPasswordReset() error = %v", err)
	}
	if err := database.CreateRefreshSession(ctx, "family", "refresh", user.ID, testkit.TestThumbprint, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := database.ResetPassword(ctx, "someone-else", tokenHash, "new-password", "", time.Now()); !errors.Is(err, ErrPasswordResetTokenInvalid) {
		t.Fatalf("ResetPassword() for another account error = %v", err)
	}
	if err := database.ResetPassword(ctx, user.ID, tokenHash, "new-password", "", time.Now()); err != nil {
		t.Fatalf("ResetPassword() error = %v", err)
	}
	if err := database.ResetPassword(ctx, user.ID, tokenHash, "newer-password", "", time.Now()); !errors.Is(err, ErrPasswordResetTokenInvalid) {
		t.Fatalf("ResetPassword() reused the grant: %v", err)
	}

	if outcome, err := database.RotateRefreshSession(ctx, "family", "refresh", user.ID, testkit.TestThumbprint, SignInAlerts{},
		func(time.Time) (string, error) { return "next", nil }); err != nil || outcome == RefreshRotated {
		t.Fatalf("password reset did not revoke refresh session: %v %v", outcome, err)
	}
	_, hash, err := database.GetUserByEmail("reset-repo@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail() error = %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("new-password")); err != nil {
		t.Fatalf("new password hash comparison failed: %v", err)
	}
}

func TestExpiredPasswordResetGrantIsRefused(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()

	user, err := database.CreateUser("expired-reset@example.com", "old-password")
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}

	tokenHash := security.HashToken("expired-reset-token")
	if err := database.GrantPasswordReset(ctx, user.ID, tokenHash, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("GrantPasswordReset() error = %v", err)
	}
	if err := database.ResetPassword(ctx, user.ID, tokenHash, "new-password", "", time.Now()); !errors.Is(err, ErrPasswordResetTokenInvalid) {
		t.Fatalf("ResetPassword() error = %v, want %v", err, ErrPasswordResetTokenInvalid)
	}
	_, hash, err := database.GetUserByEmail("expired-reset@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("old-password")); err != nil {
		t.Fatalf("an expired grant changed the password: %v", err)
	}
}

func TestAPasswordResetIsEmailedOnceInAWhile(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("forgot@example.com", "old-password")
	if err != nil {
		t.Fatal(err)
	}
	ask := func(address, token string) {
		t.Helper()
		if err := database.QueuePasswordReset(ctx, address, security.HashToken(token), "https://misty.test/reset/"+token, time.Now().Add(PasswordResetTTL)); err != nil {
			t.Fatal(err)
		}
	}
	mails := func(state string) int64 {
		t.Helper()
		return count(t, database, `SELECT count(*) FROM email_outbox WHERE user_id=$1 AND kind='password_reset' AND state=$2`, user.ID, state)
	}
	works := func(token string) bool {
		t.Helper()
		owner, err := database.PasswordResetAccount(ctx, security.HashToken(token), time.Now())
		if err != nil && !errors.Is(err, ErrPasswordResetTokenInvalid) {
			t.Fatal(err)
		}
		return owner == user.ID
	}

	ask("nobody@example.com", "stranger")
	if total := count(t, database, `SELECT (SELECT count(*) FROM email_outbox)+(SELECT count(*) FROM password_reset_tokens)`); total != 0 {
		t.Fatalf("an unknown address left %d rows", total)
	}
	ask(" Forgot@Example.com ", "first")
	ask("forgot@example.com", "too-soon")
	if mails("pending") != 1 || !works("first") || works("too-soon") {
		t.Fatalf("asking twice at once: %d emails, first works %v", mails("pending"), works("first"))
	}
	if _, err := database.Conn.ExecContext(ctx, `UPDATE password_reset_tokens SET created_at=now()-interval '3 minutes'`); err != nil {
		t.Fatal(err)
	}
	ask("forgot@example.com", "second")
	if mails("pending") != 1 || mails("cancelled") != 1 || works("first") || !works("second") {
		t.Fatalf("asking again later: %d pending, %d cancelled", mails("pending"), mails("cancelled"))
	}

	mail := &fakeMailjet{}
	deliverAll(t, database, mail)
	if len(mail.sent) != 1 || mail.sent[0].To != "forgot@example.com" || !strings.Contains(mail.sent[0].Text, "https://misty.test/reset/second") {
		t.Fatalf("sent = %+v", mail.sent)
	}
	if kept := count(t, database, `SELECT count(*) FROM email_outbox WHERE link IS NOT NULL`); kept != 0 {
		t.Fatalf("%d finished rows still hold a link", kept)
	}
}

func TestAPasswordResetEmailIsNotSentAfterItsLinkExpires(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	if _, err := database.CreateUser("late-reset@example.com", "old-password"); err != nil {
		t.Fatal(err)
	}
	if err := database.QueuePasswordReset(ctx, "late-reset@example.com", security.HashToken("late"), "https://misty.test/reset/late", time.Now().Add(PasswordResetTTL)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Conn.ExecContext(ctx, `UPDATE email_outbox SET created_at=now()-interval '31 minutes'`); err != nil {
		t.Fatal(err)
	}
	mail := &fakeMailjet{}
	deliverAll(t, database, mail)
	if expired := count(t, database, `SELECT count(*) FROM email_outbox WHERE state='cancelled' AND cancel_reason='expired' AND link IS NULL`); len(mail.sent) != 0 || expired != 1 {
		t.Fatalf("sent %v, %d expired", mail.subjects(), expired)
	}
}

func TestAGoogleAccountsResetEmailCarriesNoLink(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.GoogleUser("google-reset@example.com", "google-reset-subject")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"one", "two"} {
		if err := database.QueuePasswordReset(ctx, user.Email, security.HashToken(token), "https://misty.test/reset/"+token, time.Now().Add(PasswordResetTTL)); err != nil {
			t.Fatal(err)
		}
	}
	mail := &fakeMailjet{}
	deliverAll(t, database, mail)
	if len(mail.sent) != 1 || !strings.Contains(mail.sent[0].Text, "Continue with Google") || strings.Contains(mail.sent[0].Text, "misty.test") {
		t.Fatalf("sent = %+v", mail.sent)
	}
	if tokens := count(t, database, `SELECT count(*) FROM password_reset_tokens`); tokens != 0 {
		t.Fatalf("a Google account got %d reset tokens", tokens)
	}
}
