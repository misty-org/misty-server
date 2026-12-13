package db

import (
	"encoding/json"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestOnlyAnAdministratorSetsTheSpaceVoiceKeyAndItIsStoredSealed(t *testing.T) {
	f := newAgentThreadFixture(t)
	if err := f.database.SetSpaceVoiceKey(f.ctx, f.bob.ID, f.space.ID, "sk_member"); err == nil {
		t.Fatal("a member set the Space's voice key")
	}
	if err := f.database.SetSpaceVoiceKey(f.ctx, f.alice.ID, f.space.ID, "sk_secret_voice_key"); err != nil {
		t.Fatal(err)
	}
	if key, err := f.database.SpaceVoiceKey(f.ctx, f.bob.ID, f.space.ID); err != nil || key != "sk_secret_voice_key" {
		t.Fatalf("a member's call reads %q, %v", key, err)
	}
	if plain := text(t, f.database, `SELECT (position('sk_secret'::bytea in voice_key_sealed)>0)::text FROM space_orchestrators WHERE space_id=$1`, f.space.ID); plain != "false" {
		t.Fatalf("the key is stored in the clear: %s", plain)
	}
	if _, err := f.database.SpaceVoiceKey(f.ctx, f.outsider(t).ID, f.space.ID); err == nil {
		t.Fatal("someone outside the Space read the voice key")
	}
	if err := f.database.SetSpaceVoiceKey(f.ctx, f.alice.ID, f.space.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpaceVoiceKey(f.ctx, f.bob.ID, f.space.ID); !errors.Is(err, ErrSpaceVoiceKeyMissing) {
		t.Fatalf("after removing = %v, want ErrSpaceVoiceKeyMissing", err)
	}
}

func TestVoiceTurnsAreCountedPerMemberKindAndDay(t *testing.T) {
	f := newAgentThreadFixture(t)
	if _, err := f.database.GetOrInitSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	two, none := 2, 0
	if _, err := f.database.UpdateSpaceOrchestrator(f.ctx, f.bob.ID, f.space.ID, SpaceOrchestratorPatch{VoiceTurns: &two}); err == nil {
		t.Fatal("a member changed the voice limit")
	}
	if _, err := f.database.UpdateSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID, SpaceOrchestratorPatch{VoiceTurns: &two}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.database.CountSpaceVoiceUse(f.ctx, f.bob.ID, f.space.ID, "realtime_scribe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.database.CountSpaceVoiceUse(f.ctx, f.bob.ID, f.space.ID, "realtime_scribe"); !errors.Is(err, ErrSpaceVoiceLimit) {
		t.Fatalf("a third turn = %v, want ErrSpaceVoiceLimit", err)
	}
	if err := f.database.CountSpaceVoiceUse(f.ctx, f.bob.ID, f.space.ID, "tts_websocket"); err != nil {
		t.Fatalf("speech is counted apart: %v", err)
	}
	if err := f.database.CountSpaceVoiceUse(f.ctx, f.alice.ID, f.space.ID, "realtime_scribe"); err != nil {
		t.Fatalf("each member has their own count: %v", err)
	}
	if _, err := f.database.UpdateSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID, SpaceOrchestratorPatch{VoiceTurns: &none}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CountSpaceVoiceUse(f.ctx, f.carol.ID, f.space.ID, "realtime_scribe"); !errors.Is(err, ErrSpaceVoiceLimit) {
		t.Fatalf("with no turns = %v, want ErrSpaceVoiceLimit", err)
	}
}

func TestATaskReportLandsOnceInHubsChat(t *testing.T) {
	f := newAgentThreadFixture(t)
	if _, err := f.database.GetOrInitSpaceOrchestrator(f.ctx, f.alice.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_orchestrators SET conversation_id=$2 WHERE space_id=$1`, f.space.ID, f.channel.ID); err != nil {
		t.Fatal(err)
	}
	report := json.RawMessage(`{"taskId":"task_1","outcome":"done"}`)
	for range 2 {
		if err := f.database.PostSpaceCoreReport(f.ctx, f.bob.ID, f.space.ID, "task_1", "Task finished (done).", report); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := f.database.AgentThreadMessages(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Kind != "report" || messages[0].RunnerUserID != nil {
		t.Fatalf("Hub's chat = %+v, want one report", messages)
	}
	if err := f.database.PostSpaceCoreReport(f.ctx, f.outsider(t).ID, f.space.ID, "task_2", "No.", report); err == nil {
		t.Fatal("someone outside the Space reported into Hub's chat")
	}
}
