package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

type uploadFixture struct {
	database *Database
	ctx      context.Context
	owner    *User
	guest    *User
	space    *Space
}

func newUploadFixture(t *testing.T, prefix string) uploadFixture {
	t.Helper()
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, prefix, 2)
	space := createTestSpace(t, database, ctx, people[0].ID, "Uploads")
	return uploadFixture{database: database, ctx: ctx, owner: people[0], guest: people[1], space: space}
}

func (f uploadFixture) upload(t *testing.T, name, digestCharacter string, size int64) *LibraryUpload {
	t.Helper()
	upload, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, name+".jpg", "image/jpeg", size,
		strings.Repeat(digestCharacter, 64), "library/"+name, "token-"+name, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return upload
}

func (f uploadFixture) reserved(t *testing.T) int64 {
	t.Helper()
	return count(t, f.database, `SELECT reserved_bytes FROM space_storage_usage WHERE space_id=$1`, f.space.ID)
}

func TestRejectedUploadsGiveBackTheirReservation(t *testing.T) {
	f := newUploadFixture(t, "reject_upload")
	upload := f.upload(t, "scan", "1", 500)
	if f.reserved(t) != 500 {
		t.Fatalf("reserved = %d, want 500", f.reserved(t))
	}
	if err := f.database.RejectLibraryUpload(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-scan", "lost", "x"); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an unknown state error = %v, want ErrLibraryInvalid", err)
	}
	if err := f.database.RejectLibraryUpload(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-wrong", "infected", "virus"); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("the wrong token error = %v, want ErrLibraryForbidden", err)
	}
	if err := f.database.RejectLibraryUpload(f.ctx, f.guest.ID, f.space.ID, upload.ID, "token-scan", "infected", "virus"); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("someone else's upload error = %v, want ErrLibraryNotFound", err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-scan", "uploaded_unverified", "initiated"); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("moving from a state it isn't in error = %v, want ErrLibraryConflict", err)
	}
	if err := f.database.RejectLibraryUpload(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-scan", "infected", "virus"); err != nil {
		t.Fatal(err)
	}
	if f.reserved(t) != 0 {
		t.Fatalf("reserved after rejecting = %d, want 0", f.reserved(t))
	}
	if state := text(t, f.database, `SELECT state||':'||error_code FROM space_library_uploads WHERE id=$1`, upload.ID); state != "infected:virus" {
		t.Fatalf("upload = %s, want infected:virus", state)
	}
	if err := f.database.RejectLibraryUpload(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-scan", "invalid", "again"); err != nil {
		t.Fatalf("rejecting twice error = %v", err)
	}
	if f.reserved(t) != 0 {
		t.Fatal("rejecting twice released the reservation twice")
	}
	ready := createTestImage(t, f.database, f.owner.ID, f.space.ID, "ready.jpg", "2")
	readyUpload := text(t, f.database, `SELECT id FROM space_library_uploads WHERE file_id=$1`, ready.FileID)
	if err := f.database.RejectLibraryUpload(f.ctx, f.owner.ID, f.space.ID, readyUpload, "image-token-2", "invalid", "late"); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("rejecting a finished upload error = %v, want ErrLibraryConflict", err)
	}
}

func TestExpiredUploadsAreSweptOnce(t *testing.T) {
	f := newUploadFixture(t, "expire_upload")
	stale := f.upload(t, "stale", "3", 300)
	fresh := f.upload(t, "fresh", "4", 200)
	exec(t, f.database, `UPDATE space_library_uploads SET expires_at=now()-interval '1 minute' WHERE id=$1`, stale.ID)
	expired, err := f.database.ExpireLibraryUploads(f.ctx, 0)
	if err != nil || len(expired) != 1 || expired[0].ID != stale.ID || expired[0].ObjectKey != "library/stale" {
		t.Fatalf("ExpireLibraryUploads = %#v, %v; want only the stale upload", expired, err)
	}
	if f.reserved(t) != 200 {
		t.Fatalf("reserved after expiry = %d, want only the fresh upload's 200", f.reserved(t))
	}
	if again, err := f.database.ExpireLibraryUploads(f.ctx, 10); err != nil || len(again) != 0 {
		t.Fatalf("sweeping again = %#v, %v; want nothing", again, err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, stale.ID, "token-stale", "expired", "uploaded_unverified"); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("reviving an expired upload error = %v, want ErrLibraryConflict", err)
	}
	if moved, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, fresh.ID, "token-fresh", "initiated", "uploaded_unverified"); err != nil || moved.State != "uploaded_unverified" {
		t.Fatalf("SetLibraryUploadState(fresh) = %#v, %v", moved, err)
	}
}

func TestStorageUsageIsReconciledFromWhatIsKept(t *testing.T) {
	f := newUploadFixture(t, "reconcile_upload")
	createTestImage(t, f.database, f.owner.ID, f.space.ID, "kept.jpg", "5")
	f.upload(t, "pending", "6", 64)
	exec(t, f.database, `UPDATE space_storage_usage SET used_bytes=999999,reserved_bytes=0 WHERE space_id=$1`, f.space.ID)
	updated, err := f.database.ReconcileLibraryStorageUsage(f.ctx, 0)
	if err != nil || updated < 1 {
		t.Fatalf("ReconcileLibraryStorageUsage = %d, %v; want the drifted Space fixed", updated, err)
	}
	if used := count(t, f.database, `SELECT used_bytes FROM space_storage_usage WHERE space_id=$1`, f.space.ID); used != 128 {
		t.Fatalf("used after reconciling = %d, want the one kept image's 128", used)
	}
	if f.reserved(t) != 64 {
		t.Fatalf("reserved after reconciling = %d, want 64", f.reserved(t))
	}
	if again, err := f.database.ReconcileLibraryStorageUsage(f.ctx, 1000); err != nil || again != 0 {
		t.Fatalf("reconciling again = %d, %v; want nothing left to fix", again, err)
	}
}

func TestMissingDeduplicatedObjectIsReplacedByTheNewUpload(t *testing.T) {
	f := newUploadFixture(t, "dedup_upload")
	createTestImage(t, f.database, f.owner.ID, f.space.ID, "first.jpg", "7")
	upload := f.upload(t, "second", "7", 128)
	if err := f.database.ReplaceMissingLibraryUploadDeduplicationObject(f.ctx, f.owner.ID, f.space.ID, upload.ID, "library/image-7"); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("replacing before the bytes arrived error = %v, want ErrLibraryConflict", err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-second", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.ReplaceMissingLibraryUploadDeduplicationObject(f.ctx, f.guest.ID, f.space.ID, upload.ID, "library/image-7"); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("an outsider replacing error = %v, want ErrLibraryForbidden", err)
	}
	if err := f.database.ReplaceMissingLibraryUploadDeduplicationObject(f.ctx, f.owner.ID, f.space.ID, upload.ID, "library/image-7"); err != nil {
		t.Fatal(err)
	}
	if key := text(t, f.database, `SELECT r2_object_key FROM library_blobs WHERE sha256=$1 AND lifecycle_state='ready'`, strings.Repeat("7", 64)); key != "library/second" {
		t.Fatalf("blob key = %s, want the new upload's object", key)
	}
	if err := f.database.ReplaceMissingLibraryUploadDeduplicationObject(f.ctx, f.owner.ID, f.space.ID, upload.ID, "library/image-7"); err != nil {
		t.Fatalf("replacing again error = %v, want nil", err)
	}
	if err := f.database.ReplaceMissingLibraryUploadDeduplicationObject(f.ctx, f.owner.ID, f.space.ID, upload.ID, "library/second"); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("naming its own object as missing error = %v, want ErrLibraryConflict", err)
	}
}
