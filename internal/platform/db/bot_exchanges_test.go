package db

import (
	"errors"
	"testing"
	"time"
)

func TestQueuedOpsIncludeBotDelegateAndBotAnswer(t *testing.T) {
	if !ValidQueuedOp(OpBotDelegate) {
		t.Fatalf("expected %q to be a valid queued op", OpBotDelegate)
	}
	if !ValidQueuedOp(OpBotAnswer) {
		t.Fatalf("expected %q to be a valid queued op", OpBotAnswer)
	}
	if ValidQueuedOp("bot.forged") {
		t.Fatal("unexpected unknown op accepted")
	}
}

func TestBotExchangeStricterModeDepthAndDefaultTTL(t *testing.T) {
	if got := EffectiveBotExchangeMode("bypass", "approved_ahead"); got != "approved_ahead" {
		t.Fatalf("EffectiveBotExchangeMode(bypass, approved_ahead) = %q, want approved_ahead", got)
	}
	if got := EffectiveBotExchangeMode("ask", "bypass"); got != "ask" {
		t.Fatalf("EffectiveBotExchangeMode(ask, bypass) = %q, want ask", got)
	}
	if err := ValidateDelegationDepth("delegate", 0); err != nil {
		t.Fatalf("depth 0 delegate failed: %v", err)
	}
	if err := ValidateDelegationDepth("delegate", 1); err != nil {
		t.Fatalf("depth 1 delegate failed: %v", err)
	}
	if err := ValidateDelegationDepth("delegate", 2); !errors.Is(err, ErrBotDelegationDepth) {
		t.Fatalf("depth 2 delegate = %v, want ErrBotDelegationDepth", err)
	}
	if defaultDelegateExchangeTTL != 24*time.Hour {
		t.Fatalf("defaultDelegateExchangeTTL = %v, want 24h", defaultDelegateExchangeTTL)
	}
}
