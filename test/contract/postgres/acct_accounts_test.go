package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func acctLeaving(t *testing.T, database *Database, ctx context.Context, email string) *User {
	t.Helper()
	user, err := database.CreateUser(email, "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BeginAccountDeletion(ctx, user.ID, "deletion_"+user.ID, security.HashToken("status-"+user.ID), 0); err != nil {
		t.Fatalf("BeginAccountDeletion() error = %v", err)
	}
	return user
}

func TestAcctAnAccountBeingDeletedGetsNoNewSessionOrComputer(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	leaving := acctLeaving(t, database, ctx, "acct-leaving@example.com")
	sessionHash := security.HashToken("acct-leaving-session")
	err := database.CreateRefreshSession(ctx, sessionHash, security.HashToken("acct-leaving-refresh"), leaving.ID, time.Now().Add(time.Hour))
	if !errors.Is(err, ErrAccountNotActive) {
		t.Fatalf("CreateRefreshSession(leaving) error = %v, want ErrAccountNotActive", err)
	}
	TestingClearSessionCache()
	if userID, err := database.GetSessionUserID(sessionHash); err != nil || userID != "" {
		t.Fatalf("a refused session still signs in: %q, %v", userID, err)
	}
	if _, err := database.HelloAccountDevice(ctx, leaving.ID, "", testDevice(7)); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("HelloAccountDevice(leaving) error = %v, want ErrAccountNotFound", err)
	}
	if devices, err := database.AccountDevices(ctx, leaving.ID); err != nil || len(devices) != 0 {
		t.Fatalf("devices of a leaving account = %#v, %v", devices, err)
	}
}

func TestAcctRemovingAComputerWithoutASessionSignsNothingOut(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("acct-device-bare@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	hash := security.HashToken("acct-device-bare-session")
	if err := database.CreateSession(hash, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(3)); err != nil {
		t.Fatal(err)
	}
	removed, err := database.RemoveAccountDevice(ctx, user.ID, testDevice(3).ID)
	if err != nil || removed.SignedOut || removed.SessionID != "" || removed.EndpointID != testDevice(3).EndpointID {
		t.Fatalf("RemoveAccountDevice() = %#v, %v; want the computer gone and nothing signed out", removed, err)
	}
	TestingClearSessionCache()
	if userID, err := database.GetSessionUserID(hash); err != nil || userID != user.ID {
		t.Fatalf("an unrelated session was signed out: %q, %v", userID, err)
	}
}

func TestAcctASuspendedAccountKeepsItsLimits(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("acct-suspended-limits@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RequireAccountWritable(ctx, user.ID); err != nil {
		t.Fatalf("a new account is not writable: %v", err)
	}
	if err := database.SetAccountLimits(ctx, user.ID, AccountLimits{Devices: limit(2), StorageBytes: limit(1 << 20)}); err != nil {
		t.Fatal(err)
	}
	if err := database.SuspendAccount(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	limits, err := database.AccountLimitsFor(ctx, user.ID)
	if err != nil || limits.Devices == nil || *limits.Devices != 2 || limits.StorageBytes == nil || *limits.StorageBytes != 1<<20 || limits.Spaces != nil {
		t.Fatalf("AccountLimitsFor(suspended) = %#v, %v", limits, err)
	}
}

func TestAcctAPasswordOnlyOpensAPasswordAccount(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	google, err := database.GoogleUser("acct-google@example.com", "acct-google-subject")
	if err != nil {
		t.Fatalf("GoogleUser() error = %v", err)
	}
	misty, err := database.CreateUser("acct-misty@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, userID, password string
	}{
		{"a Google account", google.ID, "password123"},
		{"no password", misty.ID, ""},
		{"no account", "", "password123"},
		{"a password past 1024 bytes", misty.ID, strings.Repeat("p", 1025)},
	} {
		if valid, err := database.VerifyUserPassword(ctx, tc.userID, tc.password); err != nil || valid {
			t.Errorf("%s: VerifyUserPassword() = %v, %v; want false", tc.name, valid, err)
		}
	}
	token := security.HashToken("acct-google-reset")
	if err := database.GrantPasswordReset(ctx, google.ID, token, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := database.ResetPassword(ctx, google.ID, token, "new-password-123", "", time.Now()); !errors.Is(err, ErrNoPasswordAccount) {
		t.Fatalf("ResetPassword(Google account) error = %v, want ErrNoPasswordAccount", err)
	}
	if valid, err := database.VerifyUserPassword(ctx, google.ID, "new-password-123"); err != nil || valid {
		t.Fatalf("a reset gave a Google account a password: %v, %v", valid, err)
	}
}

func TestAcctStatusFieldsChangeOnlyWhatIsNamed(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("acct-status-fields@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.SetChosenStatus(ctx, user.ID, ChosenStatus{Chosen: "dnd", CustomText: "Heads down"}); err != nil {
		t.Fatal(err)
	}
	got, err := database.SetChosenStatusFields(ctx, user.ID, ChosenStatus{Chosen: "invisible", CustomText: "ignored", CustomEmoji: " 🎧 "}, []string{"custom_emoji"})
	if err != nil || got.Chosen != "dnd" || got.CustomText != "Heads down" || got.CustomEmoji != "🎧" {
		t.Fatalf("SetChosenStatusFields(custom_emoji) = %#v, %v", got, err)
	}
	statuses, err := database.ChosenStatuses(ctx, []string{user.ID})
	if err != nil || statuses[user.ID].CustomEmoji != "🎧" || statuses[user.ID].Chosen != "dnd" {
		t.Fatalf("stored status = %#v, %v", statuses[user.ID], err)
	}
	if _, err := database.SetChosenStatusFields(ctx, user.ID, ChosenStatus{CustomEmoji: strings.Repeat("🎧", 33)}, []string{"custom_emoji"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an emoji past 32 characters error = %v, want ErrSpaceInvalid", err)
	}
}

func TestAcctTranscriptSpeakerNamesHaveALimit(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("acct-voice-speakers@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	transcript := VoiceTranscript{ID: "5f0c3a52-8e1b-4c4e-9a59-acc7acc7acc7", Title: "Standup", Source: VoiceSource{Kind: "recording"},
		Turns: []VoiceTurn{{Speaker: "s1", Text: "Morning", Start: 0, End: 1}}}
	if err := database.SaveVoiceTranscript(ctx, user.ID, transcript); err != nil {
		t.Fatalf("SaveVoiceTranscript() error = %v", err)
	}
	names := map[string]string{}
	for index := range 65 {
		names["s"+strings.Repeat("x", index)] = "Person"
	}
	if err := database.UpdateVoiceTranscript(ctx, user.ID, transcript.ID, names, "", ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("UpdateVoiceTranscript(65 speakers) error = %v, want ErrSpaceInvalid", err)
	}
	stored, err := database.VoiceTranscript(ctx, user.ID, transcript.ID)
	if err != nil || len(stored.Speakers) != 0 {
		t.Fatalf("speakers after a refused update = %#v, %v", stored.Speakers, err)
	}
}

func TestAcctTheDatabaseAddressQuotesItsParts(t *testing.T) {
	t.Setenv("DB_HOST", "localhost")
	t.Setenv("DB_PORT", "5432")
	t.Setenv("DB_USER", "misty")
	t.Setenv("DB_PASSWORD", "it's")
	t.Setenv("DB_NAME", "misty")
	dsn := (&Database{}).GetDSN()
	if !strings.Contains(dsn, "port='5432'") || !strings.Contains(dsn, `password='it\'s'`) || !strings.Contains(dsn, "sslmode=disable") {
		t.Fatalf("GetDSN() = %q", dsn)
	}
}
