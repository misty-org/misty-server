package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestServerOwnerCodeHashOnlyAndReissueInvalidatesPrior(t *testing.T) {
	database := openTestDatabase(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	ctx := context.Background()

	hasOwner, err := database.HasServerOwner(ctx)
	if err != nil || hasOwner {
		t.Fatalf("HasServerOwner() = %v, %v; want false, nil", hasOwner, err)
	}

	first, err := database.IssueServerOwnerCode(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("IssueServerOwnerCode() error = %v", err)
	}
	groups := strings.Split(first, "-")
	if len(groups) != 8 {
		t.Fatalf("owner code %q does not have 8 dash-separated groups", first)
	}
	for _, g := range groups {
		if len(g) != 4 {
			t.Fatalf("group %q in %q has len %d, want 4", g, first, len(g))
		}
	}

	// Verify only the SHA-256 hash is stored and plaintext never appears in DB.
	normalized := NormalizeServerOwnerCode(first)
	wantHash := sha256.Sum256([]byte(normalized))
	var storedHash []byte
	var rowCount int
	err = database.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM server_owner_codes`).Scan(&rowCount); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT code_hash FROM server_owner_codes LIMIT 1`).Scan(&storedHash)
	})
	if err != nil {
		t.Fatalf("inspect server_owner_codes: %v", err)
	}
	if rowCount != 1 || !bytes.Equal(storedHash, wantHash[:]) {
		t.Fatalf("stored hash mismatch: count=%d len=%d", rowCount, len(storedHash))
	}
	if bytes.Contains(storedHash, []byte(first)) || bytes.Contains(storedHash, []byte(normalized)) {
		t.Fatal("plaintext owner code appeared in stored hash column")
	}

	// Issuing a new code invalidates the prior unused code.
	second, err := database.IssueServerOwnerCode(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("second IssueServerOwnerCode() error = %v", err)
	}
	if second == first {
		t.Fatal("second code matched first code")
	}
	person := newPeople(t, database, "reissue", 1)[0]
	if err := database.ClaimServerOwner(ctx, person.ID, first); !errors.Is(err, ErrOwnerCodeInvalid) {
		t.Fatalf("claiming with superseded code = %v, want ErrOwnerCodeInvalid", err)
	}
	if err := database.ClaimServerOwner(ctx, person.ID, second); err != nil {
		t.Fatalf("claiming with latest code = %v, want nil", err)
	}
}

func TestServerOwnerCodeSingleUseAndRefusesOnceOwned(t *testing.T) {
	database := openTestDatabase(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	ctx := context.Background()

	code, err := database.IssueServerOwnerCode(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("IssueServerOwnerCode() error = %v", err)
	}
	people := newPeople(t, database, "claim", 2)

	// Normalize whitespace/lowercase input still works.
	if err := database.ClaimServerOwner(ctx, people[0].ID, " "+strings.ToLower(code)+" "); err != nil {
		t.Fatalf("ClaimServerOwner() error = %v", err)
	}
	if has, err := database.HasServerOwner(ctx); err != nil || !has {
		t.Fatalf("HasServerOwner() = %v, %v; want true, nil", has, err)
	}
	if isOwner, err := database.IsServerOwner(ctx, people[0].ID); err != nil || !isOwner {
		t.Fatalf("IsServerOwner(owner) = %v, %v; want true, nil", isOwner, err)
	}
	if isOwner, err := database.IsServerOwnerUser(ctx, people[1].ID); err != nil || isOwner {
		t.Fatalf("IsServerOwnerUser(other) = %v, %v; want false, nil", isOwner, err)
	}
	acct, err := database.OperatorAccountByID(ctx, people[0].ID)
	if err != nil || !acct.Owner {
		t.Fatalf("OperatorAccountByID(owner) = %+v, %v; want Owner=true", acct, err)
	}

	// Second claim and re-issue must fail with ErrServerAlreadyOwned.
	if err := database.ClaimServerOwner(ctx, people[1].ID, code); !errors.Is(err, ErrServerAlreadyOwned) {
		t.Fatalf("second claim = %v, want ErrServerAlreadyOwned", err)
	}
	if _, err := database.IssueServerOwnerCode(ctx, 30*time.Minute); !errors.Is(err, ErrServerAlreadyOwned) {
		t.Fatalf("IssueServerOwnerCode() when owned = %v, want ErrServerAlreadyOwned", err)
	}
}

func TestServerOwnerCodeExpiryAndAttemptLockoutPersistAcrossRollbacks(t *testing.T) {
	database := openTestDatabase(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	ctx := context.Background()

	person := newPeople(t, database, "brute", 1)[0]

	// Expired code is refused.
	expiredCode, err := database.IssueServerOwnerCode(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE server_owner_codes SET expires_at = now() - interval '1 minute'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.ClaimServerOwner(ctx, person.ID, expiredCode); !errors.Is(err, ErrOwnerCodeExpired) {
		t.Fatalf("expired code = %v, want ErrOwnerCodeExpired", err)
	}

	// Issue fresh code and exhaust attempts even when VerifyAndConsumeOwnerCodeTx returns error and rolls back tx.
	liveCode, err := database.IssueServerOwnerCode(ctx, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= DefaultServerOwnerCodeMaxAttempts; i++ {
		err := database.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
			return database.VerifyAndConsumeOwnerCodeTx(ctx, tx, "AAAA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH", person.ID)
		})
		if i < DefaultServerOwnerCodeMaxAttempts {
			if !errors.Is(err, ErrOwnerCodeInvalid) {
				t.Fatalf("wrong try %d = %v, want ErrOwnerCodeInvalid", i, err)
			}
		} else if !errors.Is(err, ErrOwnerCodeExhausted) {
			t.Fatalf("wrong try %d = %v, want ErrOwnerCodeExhausted", i, err)
		}
	}

	// Verify attempts persisted in DB and even the real code is now locked out.
	var attempts int
	if err := database.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT attempts FROM server_owner_codes WHERE used_at IS NULL ORDER BY created_at DESC LIMIT 1`).Scan(&attempts)
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != DefaultServerOwnerCodeMaxAttempts {
		t.Fatalf("attempts = %d, want %d", attempts, DefaultServerOwnerCodeMaxAttempts)
	}
	if err := database.ClaimServerOwner(ctx, person.ID, liveCode); !errors.Is(err, ErrOwnerCodeExhausted) {
		t.Fatalf("real code after lockout = %v, want ErrOwnerCodeExhausted", err)
	}
}

func TestCreateOwnerWithCodeCreatesVerifiedOwnerAndPreservesCodeOnConflict(t *testing.T) {
	database := openTestDatabase(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	ctx := context.Background()

	existing := newPeople(t, database, "taken", 1)[0]
	code, err := database.IssueServerOwnerCode(ctx, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// Taken email rolls back without burning the valid owner code.
	if _, err := database.CreateOwnerWithCode(ctx, "fresh_owner", existing.Email, "correct horse!", code); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("CreateOwnerWithCode(taken email) = %v, want ErrEmailTaken", err)
	}
	if has, err := database.HasServerOwner(ctx); err != nil || has {
		t.Fatalf("HasServerOwner() after conflict = %v, %v; want false", has, err)
	}

	// Valid creation atomically creates verified misty account + consumes code + inserts server_owner.
	owner, err := database.CreateOwnerWithCode(ctx, "fresh_owner", "fresh-owner@example.com", "correct horse!", code)
	if err != nil {
		t.Fatalf("CreateOwnerWithCode() error = %v", err)
	}
	if owner.Provider != "misty" || owner.Username != "fresh_owner" || owner.Email != "fresh-owner@example.com" {
		t.Fatalf("created owner = %+v", owner)
	}
	var verified bool
	if err := database.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT email_verified_at IS NOT NULL FROM users WHERE id = $1`, owner.ID).Scan(&verified)
	}); err != nil || !verified {
		t.Fatalf("owner email_verified_at = %v, %v; want true", verified, err)
	}
	if isOwner, err := database.IsServerOwner(ctx, owner.ID); err != nil || !isOwner {
		t.Fatalf("IsServerOwner(created) = %v, %v; want true", isOwner, err)
	}
}

func TestLegacyEnvOwnerEmailStillRecognized(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	t.Setenv("MISTY_OWNER_EMAIL", "legacy-owner@example.com")

	// Before the Google user exists, HasServerOwner is still false.
	if has, err := database.HasServerOwner(ctx); err != nil || has {
		t.Fatalf("HasServerOwner() before google user = %v, %v; want false", has, err)
	}
	legacy, err := database.GoogleUser("legacy-owner@example.com", "google-sub-legacy-1")
	if err != nil {
		t.Fatalf("GoogleUser() error = %v", err)
	}
	if has, err := database.HasServerOwner(ctx); err != nil || !has {
		t.Fatalf("HasServerOwner() with legacy google owner = %v, %v; want true", has, err)
	}
	if isOwner, err := database.IsServerOwner(ctx, legacy.ID); err != nil || !isOwner {
		t.Fatalf("IsServerOwner(legacy) = %v, %v; want true", isOwner, err)
	}
	if _, err := database.IssueServerOwnerCode(ctx, 30*time.Minute); !errors.Is(err, ErrServerAlreadyOwned) {
		t.Fatalf("IssueServerOwnerCode() with legacy owner = %v, want ErrServerAlreadyOwned", err)
	}
}

func TestAServerWithoutItsOwnerCanGetAnotherOne(t *testing.T) {
	t.Setenv("MISTY_OWNER_EMAIL", "")
	f := newReportsFixture(t)
	people := newPeople(t, f.database, "leaves", 2)
	for n, person := range people {
		code, err := f.database.IssueServerOwnerCode(f.ctx, 30*time.Minute)
		if err != nil {
			t.Fatalf("a code for person %d = %v", n, err)
		}
		if err := f.database.ClaimServerOwner(f.ctx, person.ID, code); err != nil {
			t.Fatalf("person %d claims = %v", n, err)
		}
		if n == 0 {
			f.deleteAccount(t, person)
			if has, err := f.database.HasServerOwner(f.ctx); err != nil || has {
				t.Fatalf("after its owner left, HasServerOwner() = %v, %v", has, err)
			}
		}
	}
}
