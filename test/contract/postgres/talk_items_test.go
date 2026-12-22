package db

import (
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestTalkMessagesShareOnlyArtifactsOfTheirSpace(t *testing.T) {
	f := newArtifactsFixture(t, "tma")
	report := f.create(t, f.crew.ID, "report.md", "# report")
	chart := f.create(t, f.owner.ID, "chart.md", "# chart")
	send := func(ids ...string) (*SpaceMessage, error) {
		message, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.rest.ID, f.space.ID, plainSpans("see"), ids, nil, "", "")
		return message, err
	}
	if _, err := send(report.ID, newArtifactID()); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sharing an artifact that doesn't exist: %v", err)
	}
	if _, err := send("not an artifact"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sharing a malformed artifact id: %v", err)
	}
	if _, err := send(report.ID, chart.ID); err != nil {
		t.Fatal(err)
	}
	messages, err := f.database.SpaceMessages(f.ctx, f.crew.ID, f.space.ID, 0, 10)
	if err != nil || len(messages) != 1 {
		t.Fatalf("SpaceMessages = %#v, %v", messages, err)
	}
	ids := []string{}
	for _, artifact := range messages[0].Artifacts {
		ids = append(ids, artifact.ID)
	}
	if !slices.Equal(messages[0].ArtifactIDs, []string{report.ID, chart.ID}) || !slices.Equal(ids, []string{report.ID, chart.ID}) {
		t.Fatalf("shared artifacts = %v / %v", messages[0].ArtifactIDs, ids)
	}
	if _, err := f.database.SpaceMessages(f.ctx, f.stranger.ID, f.space.ID, 0, 10); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger reading the Space chat: %v", err)
	}
}
