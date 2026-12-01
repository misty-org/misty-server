package accounts_test

import (
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/accounts"
)

func TestUserCodesUseTheAlphabetAndReadBack(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		code, err := accounts.NewUserCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != accounts.UserCodeLength {
			t.Fatalf("code %q is not %d letters", code, accounts.UserCodeLength)
		}
		for _, r := range code {
			if !strings.ContainsRune(accounts.UserCodeAlphabet, r) {
				t.Fatalf("code %q has %q outside the alphabet", code, r)
			}
		}
		shown := accounts.FormatUserCode(code)
		if len(shown) != 9 || shown[4] != '-' {
			t.Fatalf("shown as %q", shown)
		}
		back, ok := accounts.NormalizeUserCode(strings.ToLower(shown))
		if !ok || back != code {
			t.Fatalf("NormalizeUserCode(%q) = %q, %v", shown, back, ok)
		}
		seen[code] = true
	}
	if len(seen) < 190 {
		t.Fatalf("only %d distinct codes in 200", len(seen))
	}
	for _, bad := range []string{"", "WDJB-MJH", "WDJB-MJHTB", "WDJA-MJHT", "WDJB_MJHT", "WDJ1MJHT"} {
		if _, ok := accounts.NormalizeUserCode(bad); ok {
			t.Fatalf("NormalizeUserCode(%q) accepted", bad)
		}
	}
	if link := accounts.DeviceVerificationLink("WDJBMJHT"); link != "misty://device?code=WDJB-MJHT" {
		t.Fatalf("link = %q", link)
	}
}

func TestDeviceSignInIDsAndNames(t *testing.T) {
	id, err := accounts.NewDeviceSignInID()
	if err != nil || !accounts.ValidDeviceSignInID(id) {
		t.Fatalf("NewDeviceSignInID() = %q, %v", id, err)
	}
	if accounts.ValidDeviceSignInID("dsi_short") || accounts.ValidDeviceSignInID("lookup") {
		t.Fatal("a malformed id passed")
	}
	if name, ok := accounts.NormalizeDeviceName("  misty-cli on studio-mac "); !ok || name != "misty-cli on studio-mac" {
		t.Fatalf("NormalizeDeviceName() = %q, %v", name, ok)
	}
	for _, bad := range []string{"", "   ", "line\nbreak", strings.Repeat("a", 65)} {
		if _, ok := accounts.NormalizeDeviceName(bad); ok {
			t.Fatalf("NormalizeDeviceName(%q) accepted", bad)
		}
	}
	if accounts.AppSessionName("studio-mac") != "Misty on studio-mac" || accounts.AppSessionName("") != "Misty" {
		t.Fatal("AppSessionName does not name the host")
	}
}
