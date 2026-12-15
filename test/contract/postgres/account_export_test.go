package db

import (
	"encoding/json"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"strings"
	"testing"
	"time"
)

func TestAccountPortableExportIncludesAuthoredDataAndNoSecrets(t *testing.T) {
	fixture := newNoteFixture(t, "account-export")
	home := createTestSpace(t, fixture.database, fixture.ctx, fixture.creator, "Creator Home")
	if _, _, err := fixture.database.TestingCreateSpaceMessage(
		fixture.ctx,
		fixture.creator,
		fixture.spaceID,
		[]MessageSpan{{Type: "text", Text: "portable message"}},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := addTestSpaceAgent(fixture.ctx, fixture.database, fixture.creator, fixture.spaceID, "agent-on-this-computer", "Writer"); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 64)
	upload, err := fixture.database.CreateLibraryUpload(
		fixture.ctx, fixture.creator, fixture.spaceID, "attachment",
		"portable-file.png", "image/png", 32, digest,
		"library/portableexport", "portable-token", time.Now().Add(time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.SetLibraryUploadState(
		fixture.ctx, fixture.creator, fixture.spaceID, upload.ID,
		"portable-token", "initiated", "uploaded_unverified",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CompleteLibraryUpload(
		fixture.ctx, fixture.creator, fixture.spaceID, upload.ID,
		"portable-token", 32, digest, "image/png", nil,
	); err != nil {
		t.Fatal(err)
	}

	export, err := fixture.database.AccountPortableExport(
		fixture.ctx, fixture.creator,
	)
	if err != nil {
		t.Fatal(err)
	}
	agents := map[string]string{}
	for _, agent := range export.Agents {
		agents[agent.SpaceID] = agent.Name
	}
	if export.FormatVersion != 3 || len(export.Spaces) != 2 ||
		len(export.Journal) != 1 || export.Journal[0].Kind != "note" || len(export.Messages) != 1 ||
		len(export.Assets) != 1 || export.Assets[0].Kind != "message_attachment" ||
		len(export.Agents) != 2 || agents[fixture.spaceID] != "Writer" || agents[home.ID] != "main" {
		t.Fatalf("portable export = %#v", export)
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ToLower(string(raw))
	for _, forbidden := range []string{
		"password_hash", "credential_ciphertext", "credential_nonce",
		"status_token", "object_key",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("portable export exposed %q: %s", forbidden, text)
		}
	}
}
