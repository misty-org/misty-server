package accounts_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
	"golang.org/x/crypto/bcrypt"
)

func storeOf(database *db.Database) accounts.Store {
	return accounts.Store{Transaction: func(ctx context.Context, _ map[string]string, work func(*sql.Tx) error) error {
		return database.SpaceTx(ctx, work)
	}}
}

func storedHash(t *testing.T, database *db.Database, id string) string {
	t.Helper()
	var hash string
	if err := database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT password_hash FROM users WHERE id=$1`, id).Scan(&hash)
	}); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestAWeakPasswordHashIsUpgradedOnceItsPasswordIsKnown(t *testing.T) {
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUser("upgrade-hash@example.test", "the typed password")
	if err != nil {
		t.Fatal(err)
	}
	cheap, _ := bcrypt.GenerateFromPassword([]byte("the typed password"), bcrypt.MinCost)
	if err := database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE users SET password_hash=$1 WHERE id=$2`, string(cheap), user.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	store := storeOf(database)
	store.UpgradePasswordHash(user.ID, "a hash that is no longer stored", "the typed password")
	if storedHash(t, database, user.ID) != string(cheap) {
		t.Fatal("a stale hash was replaced")
	}
	store.UpgradePasswordHash(user.ID, string(cheap), "the typed password")
	upgraded := storedHash(t, database, user.ID)
	if cost, _ := bcrypt.Cost([]byte(upgraded)); cost != accounts.PasswordCost {
		t.Fatalf("the hash cost is %d", cost)
	}
	if bcrypt.CompareHashAndPassword([]byte(upgraded), []byte("the typed password")) != nil {
		t.Fatal("the upgraded hash no longer matches the password")
	}
	store.UpgradePasswordHash(user.ID, upgraded, "the typed password")
	if storedHash(t, database, user.ID) != upgraded {
		t.Fatal("a hash at full cost was replaced")
	}
}

func TestAConfirmedAccountTakesAFreeUsernameWhenItsOwnIsTaken(t *testing.T) {
	database := testkit.OpenDatabase(t)
	if _, err := database.CreateUserWithUsername("confirmed_taken", "first-confirmed@example.test", "a password here"); err != nil {
		t.Fatal(err)
	}
	store := accounts.Store{Transaction: database.WithRLSContext, CreateIdentity: func(tx *sql.Tx, id, user string) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO licenses (id, user_id) VALUES ($1, $2)`, id, user)
		return err
	}}
	hash, _ := bcrypt.GenerateFromPassword([]byte("a password here"), bcrypt.MinCost)
	user, err := store.CreateConfirmedUser("confirmed_taken", "Second-Confirmed@Example.test", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	if user.Username == "confirmed_taken" || !strings.HasPrefix(user.Username, "confirmed_taken") {
		t.Fatalf("the confirmed account took %q", user.Username)
	}
	if user.Email != "second-confirmed@example.test" {
		t.Fatalf("the email was kept as %q", user.Email)
	}
	if _, err := store.CreateConfirmedUser("someone_else", "second-confirmed@example.test", string(hash)); err != accounts.ErrEmailTaken {
		t.Fatalf("a second account for the same email gave %v", err)
	}
}

func TestOnlyALiveSessionOfAnActiveAccountSignsSomeoneIn(t *testing.T) {
	database := testkit.OpenDatabase(t)
	store := storeOf(database)
	user, err := database.CreateUser("live-session@example.test", "a password here")
	if err != nil {
		t.Fatal(err)
	}
	live, expired, unknown := security.HashToken("live-token"), security.HashToken("expired-token"), security.HashToken("never-made")
	if err := store.CreateSession(live, user.ID, testkit.TestThumbprint); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSessionWithTTL(expired, user.ID, testkit.TestThumbprint, -time.Minute); err != nil {
		t.Fatal(err)
	}
	for hash, want := range map[string]string{live: user.ID, expired: "", unknown: ""} {
		if got, err := store.GetSessionUserID(hash); err != nil || got != want {
			t.Errorf("session %s gave %q %v, want %q", hash[:8], got, err, want)
		}
	}
	if err := store.DeleteSession(live); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetSessionUserID(live); got != "" {
		t.Fatal("a signed-out session still signed someone in")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.GetSessionUserIDContext(canceled, live); err == nil {
		t.Fatal("a canceled lookup reported no session instead of failing")
	}
}

func TestAnEmailFindsItsAccountWhateverItsCase(t *testing.T) {
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUser("Mixed.Case@Example.test", "a password here")
	if err != nil {
		t.Fatal(err)
	}
	found, hash, err := database.GetUserByEmail("  MIXED.case@example.TEST ")
	if err != nil || found == nil || found.ID != user.ID || hash == "" {
		t.Fatalf("lookup gave %+v %v", found, err)
	}
	if missing, _, err := database.GetUserByEmail("nobody@example.test"); err != nil || missing != nil {
		t.Fatalf("an unknown email gave %+v %v", missing, err)
	}
	if _, err := database.CreateUser("mixed.case@example.test", "a password here"); err != accounts.ErrEmailTaken {
		t.Fatalf("the same email in another case gave %v", err)
	}
}

func TestADeviceNameIsShortPrintableText(t *testing.T) {
	cases := map[string]bool{"MacBook": true, "  Studio  ": true, "": false, "   ": false,
		strings.Repeat("x", accounts.MaxDeviceNameRunes+1): false, "bad\x00name": false, "bad\xffname": false}
	for name, want := range cases {
		if _, ok := accounts.NormalizeDeviceName(name); ok != want {
			t.Errorf("%q accepted = %v", name, ok)
		}
	}
	if got := accounts.AppSessionName("MacBook"); got != "Misty on MacBook" {
		t.Fatalf("app session name %q", got)
	}
	if got := accounts.AppSessionName("\x00"); got != accounts.DefaultSessionName {
		t.Fatalf("a bad host named the session %q", got)
	}
	if accounts.DisplaySessionName(" ") != accounts.DefaultSessionName || accounts.DisplaySessionName("Phone") != "Phone" {
		t.Fatal("stored session names are shown wrongly")
	}
}
