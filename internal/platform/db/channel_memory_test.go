package db

import "testing"

func TestMemoryFileValidation(t *testing.T) {
	for _, valid := range []string{"SPACE.md", "MEMORY.md", "ws-backoff.md", "notes_2026.md"} {
		if !ValidMemoryFileName(valid) {
			t.Errorf("expected valid memory filename: %q", valid)
		}
	}
	for _, invalid := range []string{"", ".md", "../secret.md", "a/b.md", "notes.txt", "-bad.md"} {
		if ValidMemoryFileName(invalid) {
			t.Errorf("expected invalid memory filename: %q", invalid)
		}
	}
	for _, validOwner := range []string{"", "ana", "marcus.dev", "sam_1"} {
		if !ValidMemoryOwnerHandle(validOwner) {
			t.Errorf("expected valid owner handle: %q", validOwner)
		}
	}
	for _, invalidOwner := range []string{"Ana", "../ana", "a/b", ".hidden"} {
		if ValidMemoryOwnerHandle(invalidOwner) {
			t.Errorf("expected invalid owner handle: %q", invalidOwner)
		}
	}
	if got := MemoryFilePath("", "SPACE.md"); got != "memory/SPACE.md" {
		t.Fatalf("got %q", got)
	}
	if got := MemoryFilePath("ana", "ws-backoff.md"); got != "memory/ana/ws-backoff.md" {
		t.Fatalf("got %q", got)
	}
}
