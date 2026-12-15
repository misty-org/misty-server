package db

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

func TestNextScheduleTimeIntervalsAndMacros(t *testing.T) {
	base := time.Date(2026, 12, 14, 10, 15, 30, 0, time.UTC)

	got, err := NextScheduleTime("every:5m", base)
	if err != nil {
		t.Fatalf("every:5m failed: %v", err)
	}
	if want := base.Add(5 * time.Minute); !got.Equal(want) {
		t.Fatalf("every:5m = %v, want %v", got, want)
	}

	got, err = NextScheduleTime("@hourly", base)
	if err != nil {
		t.Fatalf("@hourly failed: %v", err)
	}
	if want := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("@hourly = %v, want %v", got, want)
	}

	got, err = NextScheduleTime("0 9 * * *", base)
	if err != nil {
		t.Fatalf("cron 0 9 * * * failed: %v", err)
	}
	if want := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("cron = %v, want %v", got, want)
	}

	if _, err := NextScheduleTime("invalid", base); err == nil {
		t.Fatal("expected invalid schedule error")
	}
}

func TestWebhookSignatureAndFilters(t *testing.T) {
	secret := "top-secret-key"
	body := []byte(`{"ref":"refs/heads/release/beta","action":"opened"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if !VerifyWebhookSignature(secret, body, sig) {
		t.Fatal("valid HMAC signature rejected")
	}
	if VerifyWebhookSignature(secret, body, "sha256=deadbeef") {
		t.Fatal("invalid HMAC signature accepted")
	}
	if !WebhookMatchesFilters([]string{"push", "pull_request"}, "release/*", "push", "release/beta") {
		t.Fatal("expected event and wildcard branch filter to match")
	}
	if WebhookMatchesFilters([]string{"push"}, "main", "push", "feature/x") {
		t.Fatal("expected mismatched branch to fail filter")
	}
	rendered := RenderWebhookPrompt("Handle {{event}}: {{payload}}", "push", body)
	if rendered != `Handle push: {"ref":"refs/heads/release/beta","action":"opened"}` {
		t.Fatalf("unexpected rendered prompt: %q", rendered)
	}
}
