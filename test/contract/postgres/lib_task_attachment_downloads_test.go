package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestLibATaskFileDownloadsOnlyForThoseWhoSeeItsProject(t *testing.T) {
	f := newChannelsFixture(t, "lib-task-files")
	name, access := "Secret launch", "picked"
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	picked := []string{f.crew.ID}
	if _, err := f.database.UpdateSpaceProjectSetup(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectSetupInput{Access: &access, Members: &picked}); err != nil {
		t.Fatal(err)
	}
	title := "Draft the announcement"
	task, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{ProjectID: &project.ID, Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("9", 64)
	upload, err := f.database.CreateLibraryUpload(f.ctx, f.crew.ID, f.space.ID, UploadPurposeChatAttachment, "brief.txt", "text/plain", 33,
		digest, "library/lib-brief", "lib-brief-token", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.crew.ID, f.space.ID, upload.ID, "lib-brief-token", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	done, err := f.database.CompleteLibraryUpload(f.ctx, f.crew.ID, f.space.ID, upload.ID, "lib-brief-token", 33, digest, "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	attachment := done.Attachment.ID
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.rest.ID, f.space.ID, attachment); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("another member opened an unattached upload: %v", err)
	}
	if _, err := f.database.AttachSpaceTaskFiles(f.ctx, f.crew.ID, f.space.ID, task.ID, SpaceTaskAttachInput{AttachmentIDs: []string{attachment}}); err != nil {
		t.Fatal(err)
	}
	for name, user := range map[string]*User{"the uploader": f.crew, "the owner": f.owner} {
		download, err := f.database.MessageAttachmentDownload(f.ctx, user.ID, f.space.ID, attachment)
		if err != nil || download.ObjectKey != "library/lib-brief" || download.Filename != "brief.txt" || download.ByteSize != 33 {
			t.Fatalf("%s opening the task's file = %#v, %v", name, download, err)
		}
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.rest.ID, f.space.ID, attachment); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("a member outside the project opened its task's file: %v", err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.stranger.ID, f.space.ID, attachment); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("a stranger opened a task's file: %v", err)
	}
	everyone := "everyone"
	if _, err := f.database.UpdateSpaceProjectSetup(f.ctx, f.owner.ID, f.space.ID, project.ID, SpaceProjectSetupInput{Access: &everyone}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.rest.ID, f.space.ID, attachment); err != nil {
		t.Fatalf("a member once the project is open to everyone = %v", err)
	}
}
