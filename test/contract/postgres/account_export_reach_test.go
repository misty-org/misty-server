package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAccountExportCarriesOwnAssetsAndLiveConnectionsOnly(t *testing.T) {
	fixture := newNoteFixture(t, "export-reach")
	asset, _ := readyNoteAsset(t, fixture, "export-diagram", "f")
	removed, _ := readyNoteAsset(t, fixture, "export-removed", "0")
	if err := fixture.database.DeleteNoteAsset(fixture.ctx, fixture.creator, fixture.note.ID, removed.ID); err != nil {
		t.Fatal(err)
	}
	exec(t, fixture.database, `INSERT INTO cloud_connections(id,user_id,provider,name,account_id,account_display,credential_ciphertext,credential_nonce)
		VALUES('conn-live',$1,'onedrive','Work drive','acct-1','me@work','\x0102'::bytea,'\x03'::bytea)`, fixture.creator)
	exec(t, fixture.database, `INSERT INTO cloud_connections(id,user_id,provider,name,account_id,credential_ciphertext,credential_nonce,revoked_at)
		VALUES('conn-old',$1,'dropbox','Old','acct-2','\x01'::bytea,'\x02'::bytea,now())`, fixture.creator)
	export, err := fixture.database.AccountPortableExport(fixture.ctx, fixture.creator)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Assets) != 1 || export.Assets[0].ID != asset.ID || export.Assets[0].Kind != "note" || export.Assets[0].ParentID != fixture.note.ID ||
		export.Assets[0].ByteSize != 256 || export.Assets[0].SHA256 != strings.Repeat("f", 64) {
		t.Fatalf("exported assets = %#v, want only the note's ready diagram", export.Assets)
	}
	if len(export.Connections) != 1 || export.Connections[0]["name"] != "Work drive" || export.Connections[0]["account_display"] != "me@work" {
		t.Fatalf("exported connections = %#v, want only the live Work drive", export.Connections)
	}
	if export.Account.ID != fixture.creator || export.Account.Email != userEmail(t, fixture.database, fixture.creator) {
		t.Fatalf("exported account = %#v", export.Account)
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "library/cleanup-export") || strings.Contains(string(raw), "credential") {
		t.Fatalf("the export carries storage keys or credentials: %s", raw)
	}
	theirs, err := fixture.database.AccountPortableExport(fixture.ctx, fixture.member)
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs.Assets) != 0 || len(theirs.Connections) != 0 || len(theirs.Journal) != 0 {
		t.Fatalf("a fellow member's export = %#v, want none of the creator's things", theirs)
	}
	roles := map[string]string{}
	for _, space := range theirs.Spaces {
		roles[space.ID] = space.Role
	}
	if roles[fixture.spaceID] != "member" {
		t.Fatalf("member's exported Spaces = %#v, want the shared Space as member", theirs.Spaces)
	}
}

func TestCreatingASpaceTwiceWithOneKeyMakesOne(t *testing.T) {
	database := openTestDatabase(t)
	people := directPeople(t, database, "create_once", 2)
	ctx := t.Context()
	first, err := database.CreateSpace(ctx, people[0].ID, "Launch", "request-1")
	if err != nil {
		t.Fatal(err)
	}
	again, err := database.CreateSpace(ctx, people[0].ID, "Launch", "request-1")
	if err != nil || again.Space.ID != first.Space.ID || again.Space.Name != "Launch" {
		t.Fatalf("retrying = %#v, %v; want the same Space %s", again, err, first.Space.ID)
	}
	if _, err := database.CreateSpace(ctx, people[0].ID, "Other name", "request-1"); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("reusing a key for another name error = %v, want ErrSpaceConflict", err)
	}
	if _, err := database.CreateSpace(ctx, people[0].ID, "Launch", strings.Repeat("k", 201)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an overlong key error = %v, want ErrSpaceInvalid", err)
	}
	theirs, err := database.CreateSpace(ctx, people[1].ID, "Launch", "request-1")
	if err != nil || theirs.Space.ID == first.Space.ID {
		t.Fatalf("another account's same key = %#v, %v; want a Space of its own", theirs, err)
	}
	if n := count(t, database, `SELECT count(*) FROM spaces WHERE owner_user_id=$1 AND name='Launch'`, people[0].ID); n != 1 {
		t.Fatalf("Spaces named Launch = %d, want one", n)
	}
	if _, err := database.CreateSpace(ctx, people[0].ID, "   ", ""); err == nil {
		t.Fatal("made a Space with a blank name")
	}
}
