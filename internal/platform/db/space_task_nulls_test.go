package db

import (
	"encoding/json"
	"testing"
)

// A null in the request is what takes a size, a repeat or a snooze away, so it has to be told
// apart from a field that was left out.
func TestANullIsNotLeftOut(t *testing.T) {
	var task SpaceTaskInput
	if err := json.Unmarshal([]byte(`{"estimate":null,"recurrence":null}`), &task); err != nil {
		t.Fatal(err)
	}
	if string(task.Estimate) != "null" || string(task.Recurrence) != "null" {
		t.Fatalf("estimate %q, recurrence %q", task.Estimate, task.Recurrence)
	}
	var item SpaceTaskInboxInput
	if err := json.Unmarshal([]byte(`{"snoozed_until":null}`), &item); err != nil {
		t.Fatal(err)
	}
	if string(item.SnoozedUntil) != "null" {
		t.Fatalf("snoozed until %q", item.SnoozedUntil)
	}
	var untouched SpaceTaskInput
	if err := json.Unmarshal([]byte(`{}`), &untouched); err != nil {
		t.Fatal(err)
	}
	if untouched.Estimate != nil || untouched.Recurrence != nil {
		t.Fatal("a field that was left out reads as set")
	}
}
