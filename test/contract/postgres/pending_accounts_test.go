package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"golang.org/x/crypto/bcrypt"
)

func confirmMails(t *testing.T, database *Database, address string) (pending, superseded int64) {
	t.Helper()
	pending = count(t, database, `SELECT count(*) FROM email_outbox WHERE kind='confirm_email' AND recipient=$1 AND state='pending'`, address)
	superseded = count(t, database, `SELECT count(*) FROM email_outbox WHERE kind='confirm_email' AND recipient=$1 AND state='cancelled' AND cancel_reason='superseded'`, address)
	return pending, superseded
}

func TestPendingAccountsConfirmOnceWithTheChosenPassword(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	account := PendingAccount{Username: "Newcomer", Email: " Newcomer@Example.com ", Password: "first-password"}
	if err := database.QueuePendingAccount(ctx, account, "token-one", "https://misty.test/confirm/one"); err != nil {
		t.Fatal(err)
	}
	if pending, _ := confirmMails(t, database, "newcomer@example.com"); pending != 1 {
		t.Fatalf("confirmation mails = %d, want one", pending)
	}
	hash, err := database.PendingAccountPassword(ctx, "NEWCOMER@example.com")
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte("first-password")) != nil {
		t.Fatalf("PendingAccountPassword = %q, %v; want the chosen password's hash", hash, err)
	}
	if hash, err := database.PendingAccountPassword(ctx, "nobody@example.com"); err != nil || hash != "" {
		t.Fatalf("PendingAccountPassword(unknown) = %q, %v; want nothing", hash, err)
	}
	account.Password = "second-password"
	if err := database.QueuePendingAccount(ctx, account, "token-two", "https://misty.test/confirm/two"); err != nil {
		t.Fatal(err)
	}
	if pending, superseded := confirmMails(t, database, "newcomer@example.com"); pending != 1 || superseded != 1 {
		t.Fatalf("mails after signing up again = %d pending, %d superseded; want 1 and 1", pending, superseded)
	}
	if _, err := database.ConfirmPendingAccount(ctx, "token-one", "first-password"); !errors.Is(err, ErrPendingAccountInvalid) {
		t.Fatalf("the replaced link error = %v, want ErrPendingAccountInvalid", err)
	}
	if _, err := database.ConfirmPendingAccount(ctx, "token-two", "first-password"); !errors.Is(err, ErrPendingAccountWrongPassword) {
		t.Fatalf("the old password error = %v, want ErrPendingAccountWrongPassword", err)
	}
	user, err := database.ConfirmPendingAccount(ctx, " token-two ", "second-password")
	if err != nil || user.Username != "newcomer" || user.Email != "newcomer@example.com" {
		t.Fatalf("ConfirmPendingAccount = %#v, %v", user, err)
	}
	if _, err := database.ConfirmPendingAccount(ctx, "token-two", "second-password"); !errors.Is(err, ErrPendingAccountInvalid) {
		t.Fatalf("confirming twice error = %v, want ErrPendingAccountInvalid", err)
	}
	if signedIn, _, err := database.GetUserByEmail("newcomer@example.com"); err != nil || signedIn == nil || signedIn.ID != user.ID {
		t.Fatalf("GetUserByEmail after confirming = %#v, %v", signedIn, err)
	}
	if err := database.QueuePendingAccount(ctx, PendingAccount{Username: "newcomer", Email: "else@example.com", Password: "x-password"}, "token-three", "link"); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("queueing a taken username error = %v, want ErrUsernameTaken", err)
	}
	if err := database.QueuePendingAccount(ctx, PendingAccount{Username: "no spaces allowed!", Email: "else@example.com", Password: "x-password"}, "token-four", "link"); err == nil {
		t.Fatal("queued an invalid username")
	}
}

func TestPendingAccountResendWaitsAndExpires(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	address := "waiting@example.com"
	if err := database.QueuePendingAccount(ctx, PendingAccount{Username: "waiting", Email: address, Password: "waiting-password"}, "token-a", "link-a"); err != nil {
		t.Fatal(err)
	}
	if err := database.ResendPendingAccount(ctx, address, "token-b", "link-b"); err != nil {
		t.Fatal(err)
	}
	if pending, superseded := confirmMails(t, database, address); pending != 1 || superseded != 0 {
		t.Fatalf("an immediate resend sent mail: %d pending, %d superseded", pending, superseded)
	}
	if _, err := database.ConfirmPendingAccount(ctx, "token-b", "waiting-password"); !errors.Is(err, ErrPendingAccountInvalid) {
		t.Fatalf("a refused resend's token error = %v, want ErrPendingAccountInvalid", err)
	}
	exec(t, database, `UPDATE pending_accounts SET sent_at=now()-interval '5 minutes' WHERE email=$1`, address)
	if err := database.ResendPendingAccount(ctx, "WAITING@example.com", "token-c", "link-c"); err != nil {
		t.Fatal(err)
	}
	if pending, superseded := confirmMails(t, database, address); pending != 1 || superseded != 1 {
		t.Fatalf("mails after a resend = %d pending, %d superseded; want 1 and 1", pending, superseded)
	}
	if link := text(t, database, `SELECT link FROM email_outbox WHERE recipient=$1 AND state='pending'`, address); link != "link-c" {
		t.Fatalf("pending link = %q, want link-c", link)
	}
	exec(t, database, `UPDATE pending_accounts SET expires_at=now()-interval '1 minute', sent_at=now()-interval '1 hour' WHERE email=$1`, address)
	if _, err := database.ConfirmPendingAccount(ctx, "token-c", "waiting-password"); !errors.Is(err, ErrPendingAccountInvalid) {
		t.Fatalf("an expired link error = %v, want ErrPendingAccountInvalid", err)
	}
	if hash, err := database.PendingAccountPassword(ctx, address); err != nil || hash != "" {
		t.Fatalf("an expired sign-up still has a password: %q %v", hash, err)
	}
	if err := database.ResendPendingAccount(ctx, address, "token-d", "link-d"); err != nil {
		t.Fatal(err)
	}
	if pending, _ := confirmMails(t, database, address); pending != 1 {
		t.Fatalf("an expired sign-up got another mail: %d pending", pending)
	}
}

func TestPendingAccountWhoseEmailWasTakenMeanwhile(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	if err := database.QueuePendingAccount(ctx, PendingAccount{Username: "latecomer", Email: "taken@example.com", Password: "late-password"}, "token-late", "link"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateUserWithUsername("early_bird", "taken@example.com", "password123"); err != nil {
		t.Fatal(err)
	}
	user, err := database.ConfirmPendingAccount(ctx, "token-late", "late-password")
	if !errors.Is(err, ErrEmailTaken) || user != nil {
		t.Fatalf("ConfirmPendingAccount(taken) = %#v, %v; want ErrEmailTaken", user, err)
	}
	if n := count(t, database, `SELECT count(*) FROM pending_accounts WHERE email='taken@example.com'`); n != 0 {
		t.Fatal("the pending sign-up was kept after its email was taken")
	}
	if n := count(t, database, `SELECT count(*) FROM users WHERE username='latecomer'`); n != 0 {
		t.Fatal("a second account was made for a taken email")
	}
}
