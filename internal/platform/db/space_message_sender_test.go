package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpaceMessageSenderDecoding(t *testing.T) {
	rawContent := []byte(`[{"type":"text","text":"Hello"}]`)

	personMsg := &SpaceMessage{
		SenderUserID: "user-alice",
		SenderName:   "alice",
	}
	if err := decodeScannedSpaceMessage(personMsg, rawContent, "{}", nil); err != nil {
		t.Fatalf("decode person message: %v", err)
	}
	if personMsg.SenderKind != "person" || personMsg.Sender.Kind != "person" || personMsg.SenderAgentID != "" {
		t.Fatalf("unexpected person sender: %+v", personMsg)
	}

	agentAuthor := []byte(`{"agent_id":"ag-scout","name":"Scout","steps":[]}`)
	agentMsg := &SpaceMessage{
		SenderUserID:  "user-alice",
		SenderName:    "alice",
		SenderKind:    "agent",
		SenderAgentID: "ag-scout",
	}
	if err := decodeScannedSpaceMessage(agentMsg, rawContent, "{}", agentAuthor); err != nil {
		t.Fatalf("decode agent message: %v", err)
	}
	if agentMsg.SenderKind != "agent" || agentMsg.SenderAgentID != "ag-scout" {
		t.Fatalf("expected agent sender_kind and sender_agent_id, got %+v", agentMsg)
	}
	if agentMsg.SenderName != "Scout" || agentMsg.Sender.DisplayName != "Scout" {
		t.Fatalf("expected agent display name Scout, got %+v", agentMsg.Sender)
	}
	if agentMsg.Sender.RunByUserID != "user-alice" || agentMsg.Sender.RunByName != "alice" {
		t.Fatalf("expected owner attribution alice, got %+v", agentMsg.Sender)
	}

	bareAgentMsg := &SpaceMessage{
		SenderUserID:  "user-alice",
		SenderName:    "alice",
		SenderKind:    "agent",
		SenderAgentID: "ag-bare",
	}
	if err := decodeScannedSpaceMessage(bareAgentMsg, rawContent, "{}", nil); err != nil {
		t.Fatalf("decode bare agent message: %v", err)
	}
	if bareAgentMsg.Sender.Kind != "agent" || bareAgentMsg.Sender.AgentID != "ag-bare" || bareAgentMsg.Sender.RunByName != "alice" {
		t.Fatalf("unexpected bare agent sender: %+v", bareAgentMsg.Sender)
	}
}

func TestMigrationRestoreSenderKindHasUpAndDown(t *testing.T) {
	path := filepath.Join("migrations", "20281016000000_restore_space_message_sender_kind.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(raw)
	for _, needle := range []string{
		"-- +goose Up",
		"-- +goose Down",
		"sender_kind",
		"sender_agent_id",
		"('person', 'agent', 'system')",
	} {
		if !strings.Contains(sql, needle) {
			t.Fatalf("migration missing %q", needle)
		}
	}
}
