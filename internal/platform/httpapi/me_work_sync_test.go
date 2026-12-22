package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestValidateWorkSyncArray(t *testing.T) {
	got, err := db.ValidateWorkSyncArray(nil)
	if err != nil || string(got) != "[]" {
		t.Fatalf("nil: got (%s, %v), want ([], nil)", got, err)
	}

	got, err = db.ValidateWorkSyncArray(json.RawMessage(" null "))
	if err != nil || string(got) != "[]" {
		t.Fatalf("null: got (%s, %v), want ([], nil)", got, err)
	}

	got, err = db.ValidateWorkSyncArray(json.RawMessage(` [ {"id":"local-1"} ] `))
	if err != nil || string(got) != `[{"id":"local-1"}]` {
		t.Fatalf("valid array: got (%s, %v)", got, err)
	}

	for _, invalid := range []string{`{}`, `"text"`, `123`, `[invalid`} {
		if _, err := db.ValidateWorkSyncArray(json.RawMessage(invalid)); err == nil {
			t.Errorf("expected error for %q, got nil", invalid)
		}
	}

	tooMany := "[" + strings.Repeat("1,", db.MaxWorkSyncItems+1)
	tooMany = strings.TrimSuffix(tooMany, ",") + "]"
	if _, err := db.ValidateWorkSyncArray(json.RawMessage(tooMany)); err == nil {
		t.Errorf("expected error for >%d items", db.MaxWorkSyncItems)
	}

	oversized := `["` + strings.Repeat("a", db.MaxWorkSyncColumnBytes) + `"]`
	if _, err := db.ValidateWorkSyncArray(json.RawMessage(oversized)); err == nil {
		t.Errorf("expected error for oversized payload")
	}
}
