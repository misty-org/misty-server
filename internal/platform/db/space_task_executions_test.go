package db

import (
	"strings"
	"testing"
)

func TestSanitizeTaskProgressSummaryStripsLocalPathsAndCapsLength(t *testing.T) {
	got := SanitizeTaskProgressSummary("Edited /Users/alice/secret-repo/src/auth.rs and C:\\Users\\alice\\key.pem\nReady for review")
	if strings.Contains(got, "/Users/alice") || strings.Contains(got, "C:\\Users") {
		t.Fatalf("expected local paths to be stripped, got %q", got)
	}
	if !strings.Contains(got, "[local-path]") {
		t.Fatalf("expected sanitized placeholder, got %q", got)
	}

	long := strings.Repeat("a", 500)
	capped := SanitizeTaskProgressSummary(long)
	if len([]rune(capped)) != MaxTaskProgressSummaryRunes {
		t.Fatalf("expected %d runes, got %d", MaxTaskProgressSummaryRunes, len([]rune(capped)))
	}
}
