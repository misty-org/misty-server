package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestVoiceTranscriptsStayWithTheirOwnerAndKeepSpeakerNames(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := context.Background()
	ownerUser, err := database.CreateUser("voice-owner@example.test", "password123")
	if err != nil {
		t.Fatal(err)
	}
	otherUser, err := database.CreateUser("voice-other@example.test", "password123")
	if err != nil {
		t.Fatal(err)
	}
	owner, other := ownerUser.ID, otherUser.ID
	transcript := db.VoiceTranscript{
		ID: uuid.NewString(), Title: "Standup", Source: db.VoiceSource{Kind: "tab", URL: "https://meet.example/abc", Title: "Meet"},
		Language: "en", DurationMS: 61_000,
		Turns: []db.VoiceTurn{{Speaker: "Speaker 1", Channel: "system", Start: 0, End: 2.5, Text: "Morning."}, {Speaker: "Speaker 2", Start: 3, End: 5, Text: "Hi."}},
	}
	if err := database.SaveVoiceTranscript(ctx, owner, transcript); err != nil {
		t.Fatal(err)
	}
	bad := transcript
	bad.ID, bad.Source.Kind = uuid.NewString(), "camera"
	if err := database.SaveVoiceTranscript(ctx, owner, bad); !errors.Is(err, db.ErrSpaceInvalid) {
		t.Fatalf("unknown source kind = %v", err)
	}
	if _, err := database.VoiceTranscript(ctx, other, transcript.ID); !errors.Is(err, db.ErrSpaceNotFound) {
		t.Fatalf("another person read the transcript: %v", err)
	}
	if err := database.UpdateVoiceTranscript(ctx, other, transcript.ID, map[string]string{"Speaker 1": "Mallory"}, "", ""); !errors.Is(err, db.ErrSpaceNotFound) {
		t.Fatalf("another person renamed a speaker: %v", err)
	}
	if err := database.UpdateVoiceTranscript(ctx, owner, transcript.ID, map[string]string{"Speaker 1": "Ana"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateVoiceTranscript(ctx, owner, transcript.ID, nil, "note-1", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateVoiceTranscript(ctx, owner, transcript.ID, map[string]string{"Speaker 2": " "}, "", ""); !errors.Is(err, db.ErrSpaceInvalid) {
		t.Fatalf("blank speaker name = %v", err)
	}
	got, err := database.VoiceTranscript(ctx, owner, transcript.ID)
	if err != nil || got.Speakers["Speaker 1"] != "Ana" || got.NoteID != "note-1" || len(got.Turns) != 2 || got.Turns[0].Channel != "system" || got.Source.URL != transcript.Source.URL {
		t.Fatalf("read back = %+v, %v", got, err)
	}
	if err := database.DeleteVoiceTranscript(ctx, other, transcript.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.VoiceTranscript(ctx, owner, transcript.ID); err != nil {
		t.Fatalf("another person deleted the transcript: %v", err)
	}
	if err := database.DeleteVoiceTranscript(ctx, owner, transcript.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.VoiceTranscript(ctx, owner, transcript.ID); !errors.Is(err, db.ErrSpaceNotFound) {
		t.Fatalf("deleted transcript still reads: %v", err)
	}
}
