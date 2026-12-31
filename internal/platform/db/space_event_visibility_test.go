package db

import (
	"context"
	"testing"
)

func TestSpaceEventFamiliesWithoutAnItemRule(t *testing.T) {
	for eventType, want := range map[string]bool{
		"space.updated":             true,
		"member.joined":             true,
		"owner.transferred":         true,
		"role.created":              true,
		"roles.reordered":           true,
		"emoji.created":             true,
		"sticker.created":           true,
		"automod.triggered":         false,
		"report.created":            false,
		"artifact.deleted":          true,
		PermissionsEvent:            true,
		SharedWorkspaceEvent:        false,
		"shared_workspace.changed":  false,
		"shared_workspace.reaction": false,
		"shared_workspace.typing":   false,
		"drive.changed":             false,
		"folder.updated":            false,
		"widget.created":            false,
		"sheet.updated":             false,
		"":                          false,
	} {
		got, err := spaceEventVisibleToUserTx(context.Background(), nil, "user", SpaceEvent{SpaceID: "space", EventType: eventType}, map[string]bool{})
		if err != nil {
			t.Fatalf("%q: %v", eventType, err)
		}
		if got != want {
			t.Errorf("%q visible = %v, want %v", eventType, got, want)
		}
	}
}
