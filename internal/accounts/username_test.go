package accounts_test

import (
	"testing"

	"github.com/misty-org/misty-server/internal/accounts"
)

func TestNormalizeUsername(t *testing.T) {
	for input, want := range map[string]string{
		"Misty_User":    "misty_user",
		"  mtccool668 ": "mtccool668",
	} {
		got, err := accounts.NormalizeUsername(input)
		if err != nil || got != want {
			t.Fatalf("normalizeUsername(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"ab", "has-dash", "has space", "猫猫猫", "this_username_is_more_than_thirty_characters"} {
		if _, err := accounts.NormalizeUsername(input); err == nil {
			t.Fatalf("normalizeUsername(%q) succeeded, want validation error", input)
		}
	}
}
