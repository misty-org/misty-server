package db

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateMemoryPathRules(t *testing.T) {
	valid := []string{
		"notes.md",
		"work/q4/plan.md",
		"a/b/c/d/e/f/g/h/file.txt", // 8 slashes = 8 folders deep
		"shared/team-alpha/v2.0_spec.md",
	}
	for _, p := range valid {
		got, err := ValidateMemoryPath(p)
		if err != nil || got != p {
			t.Errorf("ValidateMemoryPath(%q) = (%q, %v), want valid", p, got, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"/leading.md",
		"trailing/",
		"double//slash.md",
		"../escape.md",
		"a/../b.md",
		"./dot.md",
		"a/./b.md",
		"back\\slash.md",
		"bad\x00byte.md",
		"bad\nnewline.md",
		"a/b/c/d/e/f/g/h/i/too-deep.md", // 9 folders deep
		strings.Repeat("a", MaxMemoryPathLen+1),
	}
	for _, p := range invalid {
		if _, err := ValidateMemoryPath(p); !errors.Is(err, ErrMemoryInvalid) {
			t.Errorf("ValidateMemoryPath(%q) err = %v, want ErrMemoryInvalid", p, err)
		}
	}
}

func TestContainsMemorySecretDetection(t *testing.T) {
	secrets := []string{
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEpA...",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nabc",
		"openai: sk-proj-1234567890abcdefghijklmnop",
		"github: ghp_1234567890abcdefghij1234567890",
		"aws: AKIAIOSFODNN7EXAMPLE",
		"Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.abc",
		"db_password: password = supersecretvalue123",
		"api_key=abcdef1234567890",
		"slack: xoxb-123456789012-123456789012-abcdefgh",
	}
	for _, sample := range secrets {
		if !ContainsMemorySecret(sample) {
			t.Errorf("ContainsMemorySecret(%q) = false, want true", sample)
		}
	}

	clean := []string{
		"Remember to rotate your password manager quarterly.",
		"Use bearer of good news metaphor in release notes.",
		"Release color is teal and deployment window is Tuesday 14:00 UTC.",
		"Contact ops team when the build pipeline fails.",
	}
	for _, sample := range clean {
		if ContainsMemorySecret(sample) {
			t.Errorf("ContainsMemorySecret(%q) = true, want false", sample)
		}
	}
}

func TestResolveNextOriginPreservesUntrustedProvenance(t *testing.T) {
	uncheckedWeb := &MemoryFile{Origin: "website", Version: 1, CheckedVersion: 0, IsChecked: false}
	if got := resolveNextOrigin(uncheckedWeb, "you", "user"); got != "website" {
		t.Fatalf("unchecked website file edited by user got origin %q, want website", got)
	}
	if got := resolveNextOrigin(uncheckedWeb, "agent", "bot"); got != "website" {
		t.Fatalf("unchecked website file edited by bot got origin %q, want website", got)
	}

	checkedWeb := &MemoryFile{Origin: "website", Version: 1, CheckedVersion: 1, IsChecked: true}
	if got := resolveNextOrigin(checkedWeb, "agent", "bot"); got != "website" {
		t.Fatalf("checked website file edited by bot got origin %q, want website", got)
	}
	if got := resolveNextOrigin(checkedWeb, "you", "user"); got != "you" {
		t.Fatalf("checked website file edited by human owner got origin %q, want you", got)
	}

	ownFile := &MemoryFile{Origin: "you", Version: 2, IsChecked: false}
	if got := resolveNextOrigin(ownFile, "teammate", "user"); got != "teammate" {
		t.Fatalf("own file tainted by teammate got origin %q, want teammate", got)
	}
}
