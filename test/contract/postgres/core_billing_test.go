package db

import (
	"context"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func coreModels(value string) *string { return &value }

func coreAccount(t *testing.T, database *Database, email string, limits AccountLimits) string {
	t.Helper()
	user, _, err := database.CreateOperatorAccount(context.Background(), email, limits)
	if err != nil {
		t.Fatal(err)
	}
	return user.ID
}

func coreUsage(t *testing.T, database *Database, userID string) AccountUse {
	t.Helper()
	usage, err := database.AccountUsage(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func wantCoreUsage(t *testing.T, usage AccountUse, spent int64, left *int64, credit int64) {
	t.Helper()
	if usage.CoreSpentCents != spent || usage.CoreCreditCents != credit || (left == nil) != (usage.CoreAllowanceLeftCents == nil) ||
		(left != nil && *left != *usage.CoreAllowanceLeftCents) {
		t.Fatalf("usage = spent %d, left %v, credit %d; want spent %d, left %v, credit %d", usage.CoreSpentCents,
			usage.CoreAllowanceLeftCents, usage.CoreCreditCents, spent, left, credit)
	}
}

func TestCoreCreditsAreAddedOncePerID(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user := coreAccount(t, database, "core-credit@cloud.example", AccountLimits{CoreAllowanceCents: limit(100)})
	if err := database.AddCoreCredit(ctx, user, "pi_1", 500); err != nil {
		t.Fatal(err)
	}
	if err := database.AddCoreCredit(ctx, user, "pi_1", 500); err != nil {
		t.Fatalf("the same top-up again = %v", err)
	}
	if err := database.AddCoreCredit(ctx, user, "pi_1", 600); !errors.Is(err, ErrCoreCreditConflict) {
		t.Fatalf("the same id with other cents = %v, want ErrCoreCreditConflict", err)
	}
	if err := database.AddCoreCredit(ctx, "no-such-account", "pi_2", 500); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("an unknown account = %v, want ErrAccountNotFound", err)
	}
	if err := database.AddCoreCredit(ctx, user, "", 500); !errors.Is(err, ErrCoreInvalid) {
		t.Fatalf("an empty id = %v", err)
	}
	if err := database.AddCoreCredit(ctx, user, "pi_3", 0); !errors.Is(err, ErrCoreInvalid) {
		t.Fatalf("no cents = %v", err)
	}
	if err := database.AddCoreCredit(ctx, user, "pi_4", 250); err != nil {
		t.Fatal(err)
	}
	wantCoreUsage(t, coreUsage(t, database, user), 0, limit(100), 750)
}

func TestCoreChargesSpendTheAllowanceFirstThenCredit(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user := coreAccount(t, database, "core-split@cloud.example", AccountLimits{CoreAllowanceCents: limit(100)})
	if err := database.AddCoreCredit(ctx, user, "pi_1", 50); err != nil {
		t.Fatal(err)
	}
	if err := database.ChargeCore(ctx, user, CoreChargeChat, "chat:a", 60); err != nil {
		t.Fatal(err)
	}
	wantCoreUsage(t, coreUsage(t, database, user), 60, limit(40), 50)
	if err := database.ChargeCore(ctx, user, CoreChargeChat, "chat:a", 60); err != nil {
		t.Fatal(err)
	}
	wantCoreUsage(t, coreUsage(t, database, user), 60, limit(40), 50)
	if err := database.ChargeCore(ctx, user, CoreChargeTranscribe, "transcription:b", 70); err != nil {
		t.Fatal(err)
	}
	wantCoreUsage(t, coreUsage(t, database, user), 130, limit(0), 20)
	if access, err := database.CoreAccessFor(ctx, user); err != nil || !access.FullModels || !access.Paid {
		t.Fatalf("with credit left = %+v %v", access, err)
	}
	if err := database.ChargeCore(ctx, user, CoreChargeChat, "chat:c", 45); err != nil {
		t.Fatal(err)
	}
	wantCoreUsage(t, coreUsage(t, database, user), 175, limit(0), -25)
	if access, err := database.CoreAccessFor(ctx, user); err != nil || !access.FullModels || access.Paid || access.MayUsePaid() {
		t.Fatalf("spent out = %+v %v", access, err)
	}
	if err := database.AddCoreCredit(ctx, user, "pi_2", 30); err != nil {
		t.Fatal(err)
	}
	if access, err := database.CoreAccessFor(ctx, user); err != nil || !access.MayUsePaid() {
		t.Fatalf("topped up past the debt = %+v %v", access, err)
	}
	if err := database.ChargeCore(ctx, user, "image", "image:d", 5); !errors.Is(err, ErrCoreInvalid) {
		t.Fatalf("an unknown kind = %v", err)
	}
	if err := database.ChargeCore(ctx, user, CoreChargeChat, "chat:e", 0); err != nil {
		t.Fatalf("a free call = %v", err)
	}
	wantCoreUsage(t, coreUsage(t, database, user), 175, limit(0), 5)
}

func TestCoreAccessFollowsTheModelsAndTheAllowance(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	unlimited := coreAccount(t, database, "core-unlimited@cloud.example", AccountLimits{})
	if access, err := database.CoreAccessFor(ctx, unlimited); err != nil || !access.MayUsePaid() {
		t.Fatalf("unlimited = %+v %v", access, err)
	}
	if err := database.ChargeCore(ctx, unlimited, CoreChargeChat, "chat:a", 900); err != nil {
		t.Fatal(err)
	}
	wantCoreUsage(t, coreUsage(t, database, unlimited), 900, nil, 0)

	free := coreAccount(t, database, "core-free@cloud.example", AccountLimits{CoreModels: coreModels(CoreModelsFree), CoreAllowanceCents: limit(1000)})
	if err := database.AddCoreCredit(ctx, free, "pi_1", 500); err != nil {
		t.Fatal(err)
	}
	if access, err := database.CoreAccessFor(ctx, free); err != nil || access.FullModels || access.MayUsePaid() {
		t.Fatalf("free models = %+v %v", access, err)
	}

	empty := coreAccount(t, database, "core-empty@cloud.example", AccountLimits{CoreModels: coreModels(CoreModelsFull), CoreAllowanceCents: limit(0)})
	if access, err := database.CoreAccessFor(ctx, empty); err != nil || !access.FullModels || access.Paid {
		t.Fatalf("no allowance or credit = %+v %v", access, err)
	}
	if err := database.AddCoreCredit(ctx, empty, "pi_1", 1); err != nil {
		t.Fatal(err)
	}
	if access, err := database.CoreAccessFor(ctx, empty); err != nil || !access.MayUsePaid() {
		t.Fatalf("a cent of credit = %+v %v", access, err)
	}
}

func wantCallSeconds(t *testing.T, database *Database, userID string, want int64) {
	t.Helper()
	got := coreUsage(t, database, userID).CallSeconds
	if got < want || got > want+3 {
		t.Fatalf("call seconds = %d, want %d", got, want)
	}
}

func TestCallSecondsCountWhileInACallAndStopWhenTheyLeave(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user := coreAccount(t, database, "calls@cloud.example", AccountLimits{CallSeconds: limit(120), CallVideoHeight: limit(720)})
	allowance, err := database.CallAllowanceFor(ctx, user)
	if err != nil || !allowance.Allowed || allowance.MaxVideoHeight == nil || *allowance.MaxVideoHeight != 720 {
		t.Fatalf("allowance = %+v %v", allowance, err)
	}
	room := "space:s1:voice:c1"
	now := time.Now()
	if err := database.CallJoined(ctx, room, "PA_1", user, now.Add(-90*time.Second)); err != nil {
		t.Fatal(err)
	}
	wantCallSeconds(t, database, user, 90)
	if allowance, err := database.CallAllowanceFor(ctx, user); err != nil || !allowance.Allowed {
		t.Fatalf("under the limit = %+v %v", allowance, err)
	}
	if err := database.CallLeft(ctx, room, "PA_1", user, time.Time{}, now.Add(-30*time.Second)); err != nil {
		t.Fatal(err)
	}
	wantCallSeconds(t, database, user, 60)
	if err := database.CallJoined(ctx, room, "PA_2", user, now.Add(-70*time.Second)); err != nil {
		t.Fatal(err)
	}
	if allowance, err := database.CallAllowanceFor(ctx, user); err != nil || allowance.Allowed {
		t.Fatalf("over the limit = %+v %v", allowance, err)
	}
	if err := database.CallRoomEnded(ctx, room, now); err != nil {
		t.Fatal(err)
	}
	wantCallSeconds(t, database, user, 130)
	if err := database.CallJoined(ctx, room, "PA_X", "not-an-account", now.Add(-time.Hour)); err != nil {
		t.Fatalf("an identity that is no account = %v", err)
	}

	late := "space:s1:voice:c2"
	if err := database.CallLeft(ctx, late, "PA_3", user, now.Add(-20*time.Second), now.Add(-10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := database.CallJoined(ctx, late, "PA_3", user, now.Add(-20*time.Second)); err != nil {
		t.Fatal(err)
	}
	wantCallSeconds(t, database, user, 140)

	unlimited := coreAccount(t, database, "calls-unlimited@cloud.example", AccountLimits{})
	if allowance, err := database.CallAllowanceFor(ctx, unlimited); err != nil || !allowance.Allowed || allowance.MaxVideoHeight != nil {
		t.Fatalf("unlimited = %+v %v", allowance, err)
	}
}

func TestTheSweepClosesCallsLiveKitNoLongerHas(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user := coreAccount(t, database, "calls-sweep@cloud.example", AccountLimits{})
	now := time.Now()
	if err := database.CallJoined(ctx, "space:s2:voice:gone", "PA_1", user, now.Add(-5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := database.CallJoined(ctx, "space:s2:voice:new", "PA_2", user, now); err != nil {
		t.Fatal(err)
	}
	if err := database.CallJoined(ctx, "space:s2:voice:here", "PA_3", user, now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := database.CallJoined(ctx, "space:s2:voice:here", "PA_4", user, now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := database.CallRoomsOpen(ctx, []string{"space:s2:voice:here"}, now); err != nil {
		t.Fatal(err)
	}
	if err := database.CallRoomParticipants(ctx, "space:s2:voice:here", []string{"PA_3"}, now); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	got := coreUsage(t, database, user).CallSeconds
	if got < 300+120+120+2 || got > 300+120+120+2+4+5 {
		t.Fatalf("call seconds = %d; want the gone room closed at the sweep, PA_4 closed, PA_2 and PA_3 still counting", got)
	}
	if err := database.CallRoomsOpen(ctx, nil, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
}
