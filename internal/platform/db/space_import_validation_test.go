package db

import (
	"strings"
	"testing"
)

func TestValidImportBatchID(t *testing.T) {
	if _, err := validImportBatchID(""); err != ErrSpaceInvalid {
		t.Fatalf("empty batch id expected ErrSpaceInvalid, got %v", err)
	}
	if _, err := validImportBatchID("bad id with space"); err != ErrSpaceInvalid {
		t.Fatalf("space in batch id expected ErrSpaceInvalid, got %v", err)
	}
	if _, err := validImportBatchID(strings.Repeat("a", 129)); err != ErrSpaceInvalid {
		t.Fatalf("oversized batch id expected ErrSpaceInvalid, got %v", err)
	}
	got, err := validImportBatchID("tasks_batch-01")
	if err != nil || got != "tasks_batch-01" {
		t.Fatalf("valid batch id failed: got=%q err=%v", got, err)
	}
}
