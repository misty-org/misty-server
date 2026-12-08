package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestChosenStatusKeepsUntouchedFieldsAndExpiresCustomText(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "chosen", 2)
	me, quiet := people[0], people[1]
	statuses, err := database.ChosenStatuses(ctx, []string{me.ID, me.ID, " ", quiet.ID})
	if err != nil || len(statuses) != 2 || statuses[me.ID].Chosen != "online" || statuses[quiet.ID].Chosen != "online" {
		t.Fatalf("ChosenStatuses() = %#v, %v; want both online by default", statuses, err)
	}
	for _, bad := range []ChosenStatus{
		{Chosen: "away"},
		{Chosen: "online", CustomText: strings.Repeat("x", 129)},
		{Chosen: "online", CustomEmoji: strings.Repeat("y", 33)},
	} {
		if _, err := database.SetChosenStatus(ctx, me.ID, bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("SetChosenStatus(%#v) error = %v, want ErrSpaceInvalid", bad, err)
		}
	}
	later := time.Now().Add(time.Hour)
	if _, err := database.SetChosenStatus(ctx, me.ID, ChosenStatus{Chosen: "dnd", CustomText: "Focus", CustomEmoji: "🎧", CustomExpiresAt: &later}); err != nil {
		t.Fatal(err)
	}
	changed, err := database.SetChosenStatusFields(ctx, me.ID, ChosenStatus{CustomText: "Deep focus", Chosen: "invisible"}, []string{"custom_text"})
	if err != nil || changed.Chosen != "dnd" || changed.CustomText != "Deep focus" || changed.CustomEmoji != "🎧" || changed.CustomExpiresAt == nil {
		t.Fatalf("SetChosenStatusFields(custom_text) = %#v, %v; want only the text changed", changed, err)
	}
	changed, err = database.SetChosenStatusFields(ctx, me.ID, ChosenStatus{Chosen: "invisible"}, []string{"chosen"})
	if err != nil || changed.Chosen != "invisible" || changed.CustomText != "Deep focus" {
		t.Fatalf("SetChosenStatusFields(chosen) = %#v, %v", changed, err)
	}
	earlier := time.Now().Add(-time.Minute)
	expired, err := database.SetChosenStatusFields(ctx, me.ID, ChosenStatus{CustomExpiresAt: &earlier}, []string{"custom_expires_at"})
	if err != nil || expired.CustomText != "" || expired.CustomEmoji != "" || expired.CustomExpiresAt != nil || expired.Chosen != "invisible" {
		t.Fatalf("an expired custom status = %#v, %v; want only the chosen status left", expired, err)
	}
	statuses, err = database.ChosenStatuses(ctx, []string{me.ID})
	if err != nil || statuses[me.ID].CustomText != "" || statuses[me.ID].Chosen != "invisible" {
		t.Fatalf("ChosenStatuses after expiry = %#v, %v", statuses, err)
	}
	cleared, err := database.SetChosenStatus(ctx, me.ID, ChosenStatus{Chosen: "online", CustomExpiresAt: &later})
	if err != nil || cleared.CustomExpiresAt != nil {
		t.Fatalf("a status with no text kept its expiry: %#v, %v", cleared, err)
	}
}

func TestStatusAudienceIsSharedSpacesLessBlocks(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "audience", 3)
	me, coworker, stranger := people[0], people[1], people[2]
	space := createTestSpace(t, database, ctx, me.ID, "Studio")
	join(t, database, ctx, me.ID, space.ID, coworker)
	audience, err := database.StatusAudience(ctx, me.ID)
	if err != nil || !slices.Equal(audience, []string{coworker.ID}) {
		t.Fatalf("StatusAudience(me) = %v, %v; want the coworker", audience, err)
	}
	if theirs, err := database.StatusAudience(ctx, stranger.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("StatusAudience(stranger) = %v, %v; want nobody", theirs, err)
	}
	other := createTestSpace(t, database, ctx, coworker.ID, "Second")
	join(t, database, ctx, coworker.ID, other.ID, me)
	if audience, err := database.StatusAudience(ctx, me.ID); err != nil || len(audience) != 1 {
		t.Fatalf("a coworker in two shared Spaces counted twice: %v, %v", audience, err)
	}
	if err := database.Block(ctx, coworker.ID, me.ID); err != nil {
		t.Fatal(err)
	}
	if audience, err := database.StatusAudience(ctx, me.ID); err != nil || len(audience) != 0 {
		t.Fatalf("StatusAudience while blocked = %v, %v; want nobody", audience, err)
	}
	if err := database.Unblock(ctx, coworker.ID, me.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.LeaveSpace(ctx, me.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.LeaveSpace(ctx, coworker.ID, space.ID); err != nil {
		t.Fatal(err)
	}
	if audience, err := database.StatusAudience(ctx, me.ID); err != nil || len(audience) != 0 {
		t.Fatalf("StatusAudience after leaving = %v, %v; want nobody", audience, err)
	}
}

func TestAccountNoticesShowOnceToTheirOwner(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "notice", 2)
	me, other := people[0], people[1]
	exec(t, database, `INSERT INTO account_notices(id,user_id,kind,payload) VALUES('notice_a',$1,'space_removed','{"space_name":"Studio"}')`, me.ID)
	notices, err := database.AccountNotices(ctx, me.ID)
	if err != nil || len(notices) != 1 || notices[0].Kind != "space_removed" || !strings.Contains(string(notices[0].Payload), "Studio") {
		t.Fatalf("AccountNotices = %#v, %v", notices, err)
	}
	if theirs, err := database.AccountNotices(ctx, other.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("AccountNotices(other) = %#v, %v; want none", theirs, err)
	}
	if err := database.MarkAccountNoticeSeen(ctx, other.ID, "notice_a"); err != nil {
		t.Fatal(err)
	}
	if notices, _ := database.AccountNotices(ctx, me.ID); len(notices) != 1 {
		t.Fatal("someone else marked my notice seen")
	}
	if err := database.MarkAccountNoticeSeen(ctx, me.ID, "notice_a"); err != nil {
		t.Fatal(err)
	}
	if notices, err := database.AccountNotices(ctx, me.ID); err != nil || len(notices) != 0 {
		t.Fatalf("AccountNotices after seen = %#v, %v; want none", notices, err)
	}
}

func failureKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func TestLoginFailuresBlockPerKeyWithinTheWindow(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	window := 15 * time.Minute
	ana, ben, address := failureKey("email:ana"), failureKey("email:ben"), failureKey("ip:1.2.3.4")
	caps := []LoginFailureCap{{Key: ana, Limit: 3}, {Key: address, Limit: 0}}
	for range 2 {
		if err := database.RecordLoginFailure(ctx, []string{ana, address}, window); err != nil {
			t.Fatal(err)
		}
	}
	if blocked, _, err := database.LoginFailuresBlocked(ctx, caps, window); err != nil || blocked {
		t.Fatalf("two failures blocked = %v, %v; want open", blocked, err)
	}
	if err := database.RecordLoginFailure(ctx, []string{ana}, window); err != nil {
		t.Fatal(err)
	}
	blocked, retry, err := database.LoginFailuresBlocked(ctx, caps, window)
	if err != nil || !blocked || retry <= window-time.Minute || retry > window {
		t.Fatalf("three failures = %v retry %v, %v; want blocked for about the window", blocked, retry, err)
	}
	if other, _, err := database.LoginFailuresBlocked(ctx, []LoginFailureCap{{Key: ben, Limit: 3}}, window); err != nil || other {
		t.Fatalf("another key blocked = %v, %v; want open", other, err)
	}
	exec(t, database, `UPDATE login_failures SET failed_at=failed_at-interval '20 minutes' WHERE key=$1`, ana)
	if blocked, _, err := database.LoginFailuresBlocked(ctx, caps, window); err != nil || blocked {
		t.Fatalf("old failures blocked = %v, %v; want open", blocked, err)
	}
	if err := database.RecordLoginFailure(ctx, []string{ana}, window); err != nil {
		t.Fatal(err)
	}
	if n := count(t, database, `SELECT count(*) FROM login_failures WHERE key=$1`, ana); n != 1 {
		t.Fatalf("failures kept past the window = %d, want only the new one", n)
	}
	if err := database.ClearLoginFailures(ctx, []string{ana, address}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, database, `SELECT count(*) FROM login_failures`); n != 0 {
		t.Fatalf("failures after clearing = %d, want none", n)
	}
}
