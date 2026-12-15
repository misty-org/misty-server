package db

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (f rolesFixture) attachment(t *testing.T, name, digestCharacter string, size int64) *CompleteLibraryUploadResult {
	t.Helper()
	digest := strings.Repeat(digestCharacter, 64)
	upload, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, name, "text/plain", size,
		digest, "library/"+name, "token-"+name, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-"+name, "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	completed, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-"+name, size, digest, "text/plain", nil)
	if err != nil || completed.Attachment == nil {
		t.Fatalf("CompleteLibraryUpload(%s) = %#v, %v", name, completed, err)
	}
	return completed
}

func TestAttachmentDownloadsFollowTheMessageTheyAreIn(t *testing.T) {
	f := newRolesFixture(t, "attachment-downloads")
	stranger, err := f.database.CreateUser("attachment-downloads-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	channel := f.privateChannel(t)
	sent := f.attachment(t, "plans.txt", "b", 42)
	id := sent.Attachment.ID
	if download, err := f.database.MessageAttachmentDownload(f.ctx, f.owner.ID, f.space.ID, id); err != nil || download.Filename != "plans.txt" || download.ByteSize != 42 {
		t.Fatalf("the uploader's unsent attachment = %#v, %v", download, err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.crew.ID, f.space.ID, id); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("another member opened an unsent attachment: %v", err)
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.owner.ID, f.space.ID, channel.ID,
		[]MessageSpan{{Type: "text", Text: "the plans"}}, nil, []string{id}, ""); err != nil {
		t.Fatal(err)
	}
	if download, err := f.database.MessageAttachmentDownload(f.ctx, f.crew.ID, f.space.ID, id); err != nil || download.ObjectKey != "library/plans.txt" {
		t.Fatalf("a reader of the channel = %#v, %v", download, err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.rest.ID, f.space.ID, id); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("a member who can't read the channel opened its attachment: %v", err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, stranger.ID, f.space.ID, id); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a stranger opened the attachment: %v", err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.owner.ID, f.space.ID, "attachment_missing"); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("a missing attachment error = %v, want ErrLibraryNotFound", err)
	}
}

func TestFinishingAnUploadIsIdempotentAndChecksWhatArrived(t *testing.T) {
	f := newRolesFixture(t, "upload-finish")
	stranger, err := f.database.CreateUser("upload-finish-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	first := f.attachment(t, "first.txt", "c", 10)
	again, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, first.Upload.ID, "token-first.txt", 10, strings.Repeat("c", 64), "text/plain", nil)
	if err != nil || again.Attachment == nil || again.Attachment.ID != first.Attachment.ID || again.File.ID != first.File.ID {
		t.Fatalf("finishing twice = %#v, %v, want the same attachment", again, err)
	}
	if _, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, first.Upload.ID, "token-wrong", 10, strings.Repeat("c", 64), "text/plain", nil); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("finishing with the wrong token error = %v, want ErrLibraryForbidden", err)
	}
	digest := strings.Repeat("c", 64)
	second, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, "second.txt", "text/plain", 10,
		digest, "library/second", "token-second", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, second.ID, "token-second", 10, digest, "text/plain", nil); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("finishing before the bytes arrived error = %v, want ErrLibraryConflict", err)
	}
	if key, err := f.database.LibraryUploadDeduplicationObjectKey(f.ctx, f.owner.ID, f.space.ID, second.ID); err != nil || key != "" {
		t.Fatalf("dedup key before the bytes arrived = %q, %v", key, err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, second.ID, "token-second", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	if key, err := f.database.LibraryUploadDeduplicationObjectKey(f.ctx, f.owner.ID, f.space.ID, second.ID); err != nil || key != "library/first.txt" {
		t.Fatalf("dedup key = %q, %v, want the stored copy", key, err)
	}
	if _, err := f.database.LibraryUploadDeduplicationObjectKey(f.ctx, stranger.ID, f.space.ID, second.ID); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a stranger asked for the dedup key: %v", err)
	}
	if _, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, second.ID, "token-second", 11, digest, "text/plain", nil); !errors.Is(err, ErrLibraryUploadMismatch) {
		t.Fatalf("a size that differs from the request error = %v, want ErrLibraryUploadMismatch", err)
	}
	if upload, err := f.database.LibraryUpload(f.ctx, f.owner.ID, f.space.ID, second.ID); err != nil || upload.State != "uploaded_unverified" || upload.OriginalFilename != "second.txt" {
		t.Fatalf("LibraryUpload(owner) = %#v, %v", upload, err)
	}
	if _, err := f.database.LibraryUpload(f.ctx, f.crew.ID, f.space.ID, second.ID); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("another member read someone's upload: %v", err)
	}
	if _, err := f.database.LibraryUpload(f.ctx, stranger.ID, f.space.ID, second.ID); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a stranger read an upload: %v", err)
	}
	ready, err := f.database.LibraryReadyBlobExpectations(f.ctx, 0)
	if err != nil || len(ready) != 1 || ready[0].ObjectKey != "library/first.txt" || ready[0].ByteSize != 10 || ready[0].Source != "blob" {
		t.Fatalf("ready blobs = %#v, %v, want the one stored copy", ready, err)
	}
}

func TestUploadsNeedTheRightToUploadWhereTheyGo(t *testing.T) {
	f := newRolesFixture(t, "upload-rights")
	stranger, err := f.database.CreateUser("upload-rights-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	channel := f.privateChannel(t)
	digest := strings.Repeat("d", 64)
	start := func(user *User, conversationID, name string) error {
		_, err := f.database.CreateLibraryUploadForConversation(f.ctx, user.ID, f.space.ID, conversationID, UploadPurposeChatAttachment, name, "text/plain", 5,
			digest, "library/"+name, "token-"+name, time.Now().Add(time.Hour))
		return err
	}
	if err := start(f.crew, channel.ID, "crew.txt"); err != nil {
		t.Fatalf("a reader of the channel could not upload into it: %v", err)
	}
	if err := start(f.rest, channel.ID, "rest.txt"); err == nil {
		t.Fatal("a member who can't read the channel uploaded into it")
	}
	if err := start(stranger, "", "stranger.txt"); err == nil {
		t.Fatal("a stranger uploaded into the Space")
	}
	everyone := f.everyone(t)
	kept := slices.DeleteFunc(slices.Clone(everyone.Permissions), func(p string) bool { return p == spaces.PermissionAttachmentUpload })
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &kept}); err != nil {
		t.Fatal(err)
	}
	if err := start(f.rest, "", "plain.txt"); err == nil {
		t.Fatal("a member without attachments.upload started an upload")
	}
	if err := start(f.owner, "", "owner.txt"); err != nil {
		t.Fatalf("the owner lost the right to upload: %v", err)
	}
	if _, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, "empty.txt", "text/plain", 0,
		digest, "library/empty", "token-empty", time.Now().Add(time.Hour)); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an empty upload error = %v, want ErrLibraryInvalid", err)
	}
	if _, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, "short.txt", "text/plain", 5,
		"abc", "library/short", "token-short", time.Now().Add(time.Hour)); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an upload with a short digest error = %v, want ErrLibraryInvalid", err)
	}
}

func TestSpaceMessageAttachmentMetadataFollowsVisibleMessage(t *testing.T) {
	f := newRolesFixture(t, "message-attachment-media")
	channel := f.privateChannel(t)
	digest := strings.Repeat("d", 64)
	upload, err := f.database.CreateLibraryUpload(f.ctx, f.owner.ID, f.space.ID, UploadPurposeChatAttachment, "photo.png", "application/octet-stream", 42, digest, "library/photo.png", "token-photo", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-photo", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	file, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-photo", 42, digest, "image/png", nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(attachments []MessageAttachment) {
		t.Helper()
		if len(attachments) != 1 {
			t.Fatal(attachments)
		}
		raw, err := json.Marshal(attachments[0])
		if err != nil || !strings.Contains(string(raw), `"mime_type":"image/png"`) || !strings.Contains(string(raw), `"size_bytes":42`) || strings.Contains(string(raw), "library/photo.png") {
			t.Fatalf("attachment %s, %v", raw, err)
		}
	}
	check([]MessageAttachment{*file.Attachment})
	sent, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.owner.ID, f.space.ID, channel.ID, []MessageSpan{{Type: "text", Text: "look"}}, nil, []string{file.Attachment.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	check(sent.Attachments)
	history, err := f.database.SpaceConversationMessages(f.ctx, f.crew.ID, f.space.ID, channel.ID, 0, 10)
	if err != nil || len(history) != 1 {
		t.Fatal(history, err)
	}
	check(history[0].Attachments)
	hidden, _ := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, channel.ID, 0, 10)
	if len(hidden) != 0 {
		t.Fatal("private attachment metadata exposed")
	}
}
