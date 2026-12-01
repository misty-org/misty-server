package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func publicKey(n int) string {
	return fmt.Sprintf("%040d", n)
}

func TestCallKeysKeepTheNewestTenAndReachOnlyTheDirectsPeople(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "callkeys", 3)
	ada, bo, cy := people[0], people[1], people[2]
	if err := database.PutCallKey(ctx, ada.ID, "short", publicKey(1)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a too-short key id error = %v, want ErrSpaceInvalid", err)
	}
	if err := database.PutCallKey(ctx, ada.ID, "laptop-key", "not a key!"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a malformed public key error = %v, want ErrSpaceInvalid", err)
	}
	for n := 0; n < 11; n++ {
		if err := database.PutCallKey(ctx, ada.ID, fmt.Sprintf("device-%02d", n), publicKey(n)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err := database.PutCallKey(ctx, ada.ID, "device-05", publicKey(99)); err != nil {
		t.Fatal(err)
	}
	if err := database.PutCallKey(ctx, bo.ID, "bo-phone-1", publicKey(7)); err != nil {
		t.Fatal(err)
	}
	if err := database.PutCallKey(ctx, cy.ID, "cy-laptop-1", publicKey(8)); err != nil {
		t.Fatal(err)
	}
	makeFriends(t, database, ctx, ada, bo)
	direct, err := database.OpenDirect(ctx, ada.ID, bo.ID)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := database.DirectCallKeys(ctx, bo.ID, direct.ID)
	if err != nil {
		t.Fatal(err)
	}
	adaKeys := map[string]string{}
	for _, key := range keys {
		switch key.UserID {
		case ada.ID:
			adaKeys[key.KeyID] = key.PublicKey
		case bo.ID:
		default:
			t.Fatalf("a key of someone outside the direct came back: %#v", key)
		}
	}
	if len(adaKeys) != 10 || adaKeys["device-00"] != "" || adaKeys["device-05"] != publicKey(99) {
		t.Fatalf("ada's keys = %v, want the newest ten with device-05 replaced", adaKeys)
	}
	if len(keys) != 11 {
		t.Fatalf("keys = %d, want ada's ten and bo's one", len(keys))
	}
	if _, err := database.DirectCallKeys(ctx, cy.ID, direct.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone outside the direct read its keys: %v", err)
	}
	space := createTestSpace(t, database, ctx, ada.ID, "Shared")
	if _, err := database.DirectCallKeys(ctx, ada.ID, space.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a shared Space's keys were read as a direct's: %v", err)
	}
}

func TestInviteCodesAreOnePerAccountAndEndWithIt(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "invitecode", 3)
	first, err := database.InviteCode(ctx, people[0].ID)
	if err != nil || len(first) != 10 || strings.ToLower(first) != first {
		t.Fatalf("InviteCode() = %q, %v", first, err)
	}
	if again, err := database.InviteCode(ctx, people[0].ID); err != nil || again != first {
		t.Fatalf("a second InviteCode() = %q, %v, want %q", again, err, first)
	}
	other, err := database.InviteCode(ctx, people[1].ID)
	if err != nil || other == first {
		t.Fatalf("another account's code = %q, %v", other, err)
	}
	if name, err := database.InviterName(ctx, first); err != nil || name != people[0].Username {
		t.Fatalf("InviterName() = %q, %v, want %q", name, err, people[0].Username)
	}
	if _, err := database.InviterName(ctx, "zzzzzzzzzz"); !errors.Is(err, ErrInviteCodeNotFound) {
		t.Fatalf("an unknown code error = %v, want ErrInviteCodeNotFound", err)
	}
	if err := database.SuspendAccount(ctx, people[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InviterName(ctx, first); !errors.Is(err, ErrInviteCodeNotFound) {
		t.Fatalf("a suspended account's code still names it: %v", err)
	}
	if err := database.ResumeAccount(ctx, people[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InviterName(ctx, first); err != nil {
		t.Fatalf("a resumed account's code fails: %v", err)
	}
	if _, err := database.CloseAccount(ctx, people[1].ID, time.Now().Add(14*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InviterName(ctx, other); !errors.Is(err, ErrInviteCodeNotFound) {
		t.Fatalf("a closing account's code still names it: %v", err)
	}
}

func TestDeviceSignInIsDeliveredOnlyToTheApproverWhileTheyMayStillSignIn(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "devicedeliver", 2)
	approver, other := people[0], people[1]
	expires := time.Now().Add(time.Hour)
	if outcome, err := database.CompleteDeviceSignIn(ctx, "no-such-request", approver.ID, security.HashToken("s0"), security.HashToken("r0"), expires); err != nil || outcome != DeviceSignInGone {
		t.Fatalf("an unknown request = %v, %v", outcome, err)
	}
	idHash, code := startDeviceSignIn(t, database, "a laptop")
	if outcome, err := database.CompleteDeviceSignIn(ctx, idHash, approver.ID, security.HashToken("s1"), security.HashToken("r1"), expires); err != nil || outcome != DeviceSignInGone {
		t.Fatalf("delivery before approval = %v, %v", outcome, err)
	}
	if err := database.DecideDeviceSignIn(ctx, code, approver.ID, true); err != nil {
		t.Fatal(err)
	}
	if outcome, err := database.CompleteDeviceSignIn(ctx, idHash, other.ID, security.HashToken("s2"), security.HashToken("r2"), expires); err != nil || outcome != DeviceSignInGone {
		t.Fatalf("delivery to someone else = %v, %v", outcome, err)
	}
	if err := database.SuspendAccount(ctx, approver.ID); err != nil {
		t.Fatal(err)
	}
	if outcome, err := database.CompleteDeviceSignIn(ctx, idHash, approver.ID, security.HashToken("s3"), security.HashToken("r3"), expires); err != nil || outcome != DeviceSignInRefusedAtDelivery {
		t.Fatalf("delivery to a suspended approver = %v, %v", outcome, err)
	}
	request, found, err := database.DeviceSignInByID(ctx, idHash)
	if err != nil || !found || request.State != DeviceSignInRefused || request.ApprovedUserID != "" {
		t.Fatalf("after refusal at delivery = %#v, %v, %v", request, found, err)
	}
	if active, err := database.ActiveUserCount(ctx); err != nil || active != 0 {
		t.Fatalf("ActiveUserCount() = %d, %v, want no live sessions", active, err)
	}
	if err := database.ResumeAccount(ctx, approver.ID); err != nil {
		t.Fatal(err)
	}
	second, secondCode := startDeviceSignIn(t, database, "a phone")
	if err := database.DecideDeviceSignIn(ctx, secondCode, approver.ID, true); err != nil {
		t.Fatal(err)
	}
	if outcome, err := database.CompleteDeviceSignIn(ctx, second, approver.ID, security.HashToken("s4"), security.HashToken("r4"), expires); err != nil || outcome != DeviceSignInDelivered {
		t.Fatalf("delivery to the approver = %v, %v", outcome, err)
	}
	if active, err := database.ActiveUserCount(ctx); err != nil || active != 1 {
		t.Fatalf("ActiveUserCount() = %d, %v, want the one signed-in account", active, err)
	}
}

func TestOperatorsSeeASpacesPeopleAndLiveUploads(t *testing.T) {
	f := newRolesFixture(t, "operator-space")
	space, err := f.database.OperatorSpaceByID(f.ctx, f.space.ID)
	if err != nil || space.Name != f.space.Name || len(space.Members) != 3 || space.Members[0] != f.owner.ID {
		t.Fatalf("OperatorSpaceByID() = %#v, %v, want its three people, owner first", space, err)
	}
	if _, err := f.database.OperatorSpaceByID(f.ctx, "space_missing"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a missing Space error = %v, want ErrSpaceNotFound", err)
	}
	if jobs, err := f.database.PendingLibraryJobs(f.ctx); err != nil || len(jobs) != 0 {
		t.Fatalf("PendingLibraryJobs() = %v, %v, want none", jobs, err)
	}
	if active, err := f.database.ActiveUploadReservations(f.ctx); err != nil || active != 0 {
		t.Fatalf("ActiveUploadReservations() = %d, %v", active, err)
	}
	digest := strings.Repeat("e", 64)
	if _, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, "live.txt", "text/plain", 3,
		digest, "library/live", "token-live", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.attachment(t, "done.txt", "f", 4)
	if active, err := f.database.ActiveUploadReservations(f.ctx); err != nil || active != 1 {
		t.Fatalf("ActiveUploadReservations() = %d, %v, want only the unfinished upload", active, err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, f.space.ID, f.space.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.OperatorSpaceByID(f.ctx, f.space.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a deleted Space still shows to operators: %v", err)
	}
}
