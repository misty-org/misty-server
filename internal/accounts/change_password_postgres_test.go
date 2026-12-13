package accounts_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
	"golang.org/x/crypto/bcrypt"
)

func TestChangePasswordAgainstPostgres(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	store := accounts.Store{Transaction: func(ctx context.Context, _ map[string]string, work func(*sql.Tx) error) error {
		return database.SpaceTx(ctx, work)
	}}
	query := func(work func(*sql.Tx) error) {
		t.Helper()
		if err := database.SpaceTx(ctx, work); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(id string) string {
		var value string
		query(func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=$1`, id).Scan(&value)
		})
		return value
	}
	passwordUser, err := database.CreateUser("password-account@example.test", "typed password")
	if err != nil {
		t.Fatal(err)
	}
	googleUser, err := database.GoogleUser("google-account@example.test", "google-subject")
	if err != nil {
		t.Fatal(err)
	}
	password, google := passwordUser.ID, googleUser.ID
	thisSession, stolenSession, otherSession := security.HashToken("this"), security.HashToken("stolen"), security.HashToken("other")
	for _, row := range [][2]string{{thisSession, password}, {stolenSession, password}, {otherSession, google}} {
		if err = database.CreateSession(row[0], row[1], testkit.TestThumbprint); err != nil {
			t.Fatal(err)
		}
	}
	sessions := func() []string {
		var out []string
		query(func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT token_hash FROM sessions WHERE user_id IN ($1,$2) ORDER BY token_hash`, password, google)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var hash string
				if err := rows.Scan(&hash); err != nil {
					return err
				}
				out = append(out, hash)
			}
			return rows.Err()
		})
		return out
	}
	sorted := func(hashes ...string) string {
		if hashes[0] > hashes[1] {
			hashes[0], hashes[1] = hashes[1], hashes[0]
		}
		return strings.Join(hashes, ",")
	}

	if err = store.ChangePassword(password, "not it", "next-password", thisSession); !errors.Is(err, accounts.ErrWrongCurrentPassword) {
		t.Fatalf("a wrong current password was accepted: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(stored(password)), []byte("typed password")) != nil {
		t.Fatal("a refused change altered the password")
	}
	if len(sessions()) != 3 {
		t.Fatal("a refused change ended a session")
	}
	if err = store.ChangePassword(password, "typed password", "next-password", thisSession); err != nil {
		t.Fatalf("the change was refused: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(stored(password)), []byte("next-password")) != nil {
		t.Fatal("the new value does not open the account")
	}
	if bcrypt.CompareHashAndPassword([]byte(stored(password)), []byte("typed password")) == nil {
		t.Fatal("the old password still opens the account")
	}
	if got := strings.Join(sessions(), ","); got != sorted(otherSession, thisSession) {
		t.Fatalf("sessions after the change: %s", got)
	}
	if err = store.ChangePassword(password, "next-password", "newer-password", thisSession); err != nil {
		t.Fatalf("changing from the new password failed: %v", err)
	}
	if err = store.ChangePassword(google, "unused", "next-password", "x"); !errors.Is(err, accounts.ErrNoPasswordAccount) {
		t.Fatalf("a Google account got a password: %v", err)
	}
	if err = store.ChangePassword("nobody", "x", "y", "x"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("an unknown account was not reported: %v", err)
	}
}
