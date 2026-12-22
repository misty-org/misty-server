package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

type legacyNoteAsset struct{ ID, FileID string }

// Seed pre-retirement rows, including shared blobs, for export and retention.
func readyNoteAsset(t *testing.T, fixture noteFixture, suffix, digestCharacter string) (*legacyNoteAsset, string) {
	t.Helper()
	domain := text(t, fixture.database, `SELECT security_domain_id FROM spaces WHERE id=$1`, fixture.spaceID)
	blob := "blob_" + fixture.note.ID + digestCharacter
	key := "library/cleanup-" + suffix
	asset := &legacyNoteAsset{ID: "noteasset_" + uuid.NewString(), FileID: "file_" + uuid.NewString()}
	exec(t, fixture.database, `INSERT INTO library_blobs(id,security_domain_id,r2_object_key,sha256,byte_size,client_declared_mime_type,server_detected_mime_type,scan_status,processing_status,lifecycle_state)
 VALUES($1,$2,$3,$4,256,'image/png','image/png','skipped','ready','ready') ON CONFLICT(id) DO NOTHING`, blob, domain, key, strings.Repeat(digestCharacter, 64))
	exec(t, fixture.database, `INSERT INTO library_files(id,blob_id,security_domain_id,uploader_user_id,original_filename,intrinsic_metadata,lifecycle_state) VALUES($1,$2,$3,$4,$5,'{}','ready')`, asset.FileID, blob, domain, fixture.creator, suffix+".png")
	exec(t, fixture.database, `INSERT INTO space_note_assets(id,note_id,file_id,uploader_user_id,display_name) VALUES($1,$2,$3,$4,$5)`, asset.ID, fixture.note.ID, asset.FileID, fixture.creator, suffix+".png")
	return asset, key
}

func removeLegacyAsset(t *testing.T, fixture noteFixture, id string) {
	t.Helper()
	exec(t, fixture.database, `UPDATE space_note_assets SET lifecycle_state='deleting',deleted_at=now() WHERE id=$1`, id)
}

func removedLongAgo(t *testing.T, fixture noteFixture, asset *legacyNoteAsset) {
	t.Helper()
	removeLegacyAsset(t, fixture, asset.ID)
	exec(t, fixture.database, `UPDATE space_note_assets SET deleted_at=now()-interval '2 days' WHERE id=$1`, asset.ID)
}

func TestRemovedNoteAssetsArePurgedAfterTheSafetyWindow(t *testing.T) {
	fixture := newNoteFixture(t, "journal-purge")
	asset, key := readyNoteAsset(t, fixture, "purge", "c")
	removeLegacyAsset(t, fixture, asset.ID)
	if claims, err := fixture.database.ClaimExpiredJournalAssets(fixture.ctx, 0, 0); err != nil || len(claims) != 0 {
		t.Fatalf("claims inside the safety window = %#v, %v; want none", claims, err)
	}
	exec(t, fixture.database, `UPDATE space_note_assets SET deleted_at=now()-interval '2 days' WHERE id=$1`, asset.ID)
	claims, err := fixture.database.ClaimExpiredJournalAssets(fixture.ctx, time.Hour, 10)
	if err != nil || len(claims) != 1 {
		t.Fatalf("ClaimExpiredJournalAssets = %#v, %v; want one", claims, err)
	}
	claim := claims[0]
	if claim.Kind != JournalAssetKindNote || claim.AssetID != asset.ID || claim.FileID != asset.FileID || !claim.DeleteBlob || claim.ObjectKey != key {
		t.Fatalf("claim = %#v, want the asset's bytes at %s", claim, key)
	}
	if err := fixture.database.CompleteJournalAssetPurge(fixture.ctx, JournalAssetPurge{Kind: "elsewhere", AssetID: asset.ID}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an unknown kind error = %v, want ErrLibraryInvalid", err)
	}
	wrong := claim
	wrong.ObjectKey = "library/someone-else"
	if err := fixture.database.CompleteJournalAssetPurge(fixture.ctx, wrong); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("completing with another key error = %v, want ErrLibraryConflict", err)
	}
	again, err := fixture.database.ClaimExpiredJournalAssets(fixture.ctx, time.Hour, 10)
	if err != nil || len(again) != 1 || !again[0].DeleteBlob || again[0].ObjectKey != key {
		t.Fatalf("claiming again before completing = %#v, %v; want the same claim", again, err)
	}
	if err := fixture.database.CompleteJournalAssetPurge(fixture.ctx, claim); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		`SELECT lifecycle_state FROM space_note_assets WHERE id=$1`: "deleted",
		`SELECT lifecycle_state FROM library_files WHERE id=$1`:     "deleted",
		`SELECT lifecycle_state FROM library_blobs WHERE id=$1`:     "deleted",
	} {
		id := asset.ID
		if strings.Contains(query, "library_files") {
			id = asset.FileID
		} else if strings.Contains(query, "library_blobs") {
			id = claim.BlobID
		}
		if got := text(t, fixture.database, query, id); got != want {
			t.Fatalf("%s = %s, want %s", query, got, want)
		}
	}
	if claims, err := fixture.database.ClaimExpiredJournalAssets(fixture.ctx, time.Hour, 10); err != nil || len(claims) != 0 {
		t.Fatalf("claims after the purge = %#v, %v; want none", claims, err)
	}
}

func TestNoteAssetPurgeKeepsBytesStillInUse(t *testing.T) {
	fixture := newNoteFixture(t, "journal-shared")
	gone, _ := readyNoteAsset(t, fixture, "shared-one", "d")
	kept, _ := readyNoteAsset(t, fixture, "shared-two", "d")
	held, _ := readyNoteAsset(t, fixture, "held", "e")
	removedLongAgo(t, fixture, gone)
	claims, err := fixture.database.ClaimExpiredJournalAssets(fixture.ctx, time.Hour, 10)
	if err != nil || len(claims) != 1 {
		t.Fatalf("claims = %#v, %v; want one", claims, err)
	}
	if claims[0].AssetID != gone.ID || claims[0].DeleteBlob || claims[0].ObjectKey != "" {
		t.Fatalf("claim = %#v, want the blob another asset shares kept", claims[0])
	}
	if err := fixture.database.CompleteJournalAssetPurge(fixture.ctx, claims[0]); err != nil {
		t.Fatal(err)
	}
	if state := text(t, fixture.database, `SELECT lifecycle_state FROM library_files WHERE id=$1`, kept.FileID); state != "ready" {
		t.Fatalf("shared file = %s", state)
	}
	exec(t, fixture.database, `INSERT INTO library_legal_holds(id,security_domain_id,space_id,target_kind,target_id,reason_code)
		SELECT 'hold-1',s.security_domain_id,s.id,'file',$2,'litigation' FROM spaces s WHERE s.id=$1`, fixture.spaceID, held.FileID)
	removedLongAgo(t, fixture, held)
	claims, err = fixture.database.ClaimExpiredJournalAssets(fixture.ctx, time.Hour, 10)
	if err != nil || len(claims) != 1 || claims[0].AssetID != held.ID || claims[0].DeleteBlob || claims[0].ObjectKey != "" {
		t.Fatalf("claims on a held file = %#v, %v; want its bytes kept", claims, err)
	}
	if state := text(t, fixture.database, `SELECT lifecycle_state FROM library_files WHERE id=$1`, held.FileID); state != "ready" {
		t.Fatalf("held file = %s, want ready", state)
	}
}
