package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEndScheduleWatchOnlyChangesRunningStatus(t *testing.T) {
	item := ScheduleAttempt{ID: "a", ThreadID: "t", ChannelID: "c", Automatic: true, AttemptedAt: time.Unix(5, 0), Status: "running"}
	got, err := endScheduleWatch(item)
	want := item
	want.Status = "canceled"
	if err != nil || got != want {
		t.Fatalf("cancel returned %+v, %v", got, err)
	}
	for _, state := range []string{"", "canceled", "queued", "blocked", "unavailable", "failed", "sent", "stopped", "removed", "replied"} {
		item.Status = state
		if _, err := endScheduleWatch(item); !errors.Is(err, ErrScheduleAttemptNotRunning) {
			t.Fatalf("accepted %q: %v", state, err)
		}
	}
	// Internal callers cannot skip the reviewed configuration.
	if _, err := (&Database{}).CancelSpaceScheduleAttempt(context.Background(), "owner", "space", "schedule", "attempt", ""); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("omitted version: %v", err)
	}
}

func TestSpaceSchedulePageRejectsUnversionedAndMixedInput(t *testing.T) {
	for _, tc := range []struct {
		version, before, attempt string
		err                      error
	}{
		{"", "a", "", ErrScheduleChanged},
		{"", "", "b", ErrScheduleChanged},
		{"v", "a", "b", ErrSpaceInvalid},
	} {
		if _, err := (&Database{}).SpaceScheduleHistoryPage(context.Background(), "owner", "space", "schedule", tc.version, tc.before, tc.attempt); !errors.Is(err, tc.err) {
			t.Fatalf("unexpected result %+v: %v", tc, err)
		}
	}
}
