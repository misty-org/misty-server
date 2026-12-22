package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestSpaceGroupsAndDirectIsolationT17T18(t *testing.T) {
	f := newArtifactsFixture(t, "cedar")
	d, ctx := f.database, f.ctx
	alex, sam, jo, outsider := f.owner, f.crew, f.rest, f.stranger

	pine, err := d.TestingCreateSpace(ctx, alex.ID, "pine")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := d.TestingInviteToSpace(ctx, alex.ID, pine.ID, sam.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RespondToSpaceInvite(ctx, sam.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}

	// T17: Separate Space-scoped DMs in Cedar and Pine.
	cedarDM, created, err := d.CreateSpaceChannel(ctx, alex.ID, f.space.ID, NewSpaceChannel{
		Audience: ChannelAudienceDirect, PeerUserID: sam.ID,
	})
	if err != nil || !created || cedarDM.SpaceID != f.space.ID {
		t.Fatalf("cedar DM: %+v %v %v", cedarDM, created, err)
	}
	pineDM, created, err := d.CreateSpaceChannel(ctx, alex.ID, pine.ID, NewSpaceChannel{
		Audience: ChannelAudienceDirect, PeerUserID: sam.ID,
	})
	if err != nil || !created || pineDM.SpaceID != pine.ID || pineDM.ID == cedarDM.ID {
		t.Fatalf("pine DM: %+v %v %v", pineDM, created, err)
	}

	// Validation: < 2 participants, non-member, and blocked user rejected for Space Groups.
	if _, _, err := d.CreateSpaceChannel(ctx, alex.ID, f.space.ID, NewSpaceChannel{
		Audience: ChannelAudienceGroup, Title: "Solo", ParticipantUserIDs: []string{alex.ID},
	}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("solo group: %v", err)
	}
	if _, _, err := d.CreateSpaceChannel(ctx, alex.ID, f.space.ID, NewSpaceChannel{
		Audience: ChannelAudienceGroup, Title: "Leak", ParticipantUserIDs: []string{sam.ID, outsider.ID},
	}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("non-member group: %v", err)
	}
	if err := d.Block(ctx, jo.ID, alex.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.CreateSpaceChannel(ctx, alex.ID, f.space.ID, NewSpaceChannel{
		Audience: ChannelAudienceGroup, Title: "Blocked", ParticipantUserIDs: []string{sam.ID, jo.ID},
	}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("blocked group: %v", err)
	}
	if err := d.Unblock(ctx, jo.ID, alex.ID); err != nil {
		t.Fatal(err)
	}

	// T17: Create Cedar Space Group for Alex & Sam (Jo excluded).
	cedarGroup, created, err := d.CreateSpaceChannel(ctx, alex.ID, f.space.ID, NewSpaceChannel{
		Audience: ChannelAudienceGroup, Title: "Cedar Core", ParticipantUserIDs: []string{sam.ID},
	})
	if err != nil || !created || cedarGroup.Audience != ChannelAudienceGroup || cedarGroup.VisibleToSpace {
		t.Fatalf("cedar group: %+v %v %v", cedarGroup, created, err)
	}

	// Post attachment + secret message in Cedar Group and a message in Pine DM.
	digest := strings.Repeat("a", 64)
	upload, err := d.CreateLibraryUpload(ctx, alex.ID, f.space.ID, UploadPurposeChatAttachment, "secret.txt", "text/plain", 12, digest, "library/secret-"+uuid.NewString(), "secret-token", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetLibraryUploadState(ctx, alex.ID, f.space.ID, upload.ID, "secret-token", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	completed, err := d.CompleteLibraryUpload(ctx, alex.ID, f.space.ID, upload.ID, "secret-token", 12, digest, "text/plain", nil)
	if err != nil || completed.Attachment == nil {
		t.Fatalf("complete upload: %+v %v", completed, err)
	}
	attID := completed.Attachment.ID
	if _, _, err := d.CreateSpaceConversationMessageWithReferencesAndClientNonce(
		ctx, alex.ID, f.space.ID, cedarGroup.ID, plainSpans("cedar-secret-xyz"), nil, []string{attID}, "", "nonce-cedar-group",
	); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.CreateSpaceConversationMessageWithReferencesAndClientNonce(
		ctx, alex.ID, pine.ID, pineDM.ID, plainSpans("pine-secret-abc"), nil, nil, "", "nonce-pine-dm",
	); err != nil {
		t.Fatal(err)
	}

	// Sam sees Cedar Group, messages, search, and attachment; Jo is excluded from all of them.
	if listedChannel(t, f.rolesFixture, sam.ID, cedarGroup.ID) == nil {
		t.Fatal("Sam missing Cedar group")
	}
	if _, err := d.MessageAttachmentDownload(ctx, sam.ID, f.space.ID, attID); err != nil {
		t.Fatalf("Sam attachment download: %v", err)
	}
	if listedChannel(t, f.rolesFixture, jo.ID, cedarGroup.ID) != nil || listedChannel(t, f.rolesFixture, jo.ID, cedarDM.ID) != nil {
		t.Fatal("Jo saw private Cedar DM or group")
	}
	if _, err := d.SpaceConversationMessages(ctx, jo.ID, f.space.ID, cedarGroup.ID, 0, 20); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("Jo read Cedar group messages: %v", err)
	}
	if _, _, err := d.CreateSpaceConversationMessageWithReferencesAndClientNonce(
		ctx, jo.ID, f.space.ID, cedarGroup.ID, plainSpans("intrusion"), nil, nil, "", "nonce-jo",
	); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("Jo wrote Cedar group: %v", err)
	}
	if hits, err := d.SearchSpaceMessages(ctx, jo.ID, f.space.ID, "cedar-secret-xyz", 10); err != nil || len(hits) != 0 {
		t.Fatalf("Jo searched Cedar group: %+v %v", hits, err)
	}
	if _, err := d.MessageAttachmentDownload(ctx, jo.ID, f.space.ID, attID); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("Jo downloaded Cedar group attachment: %v", err)
	}

	// T18: Remove Sam from Cedar -> Cedar DM/group/attachments denied, Pine unaffected.
	if err := d.RemoveSpaceMember(ctx, alex.ID, f.space.ID, sam.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SpaceConversationMessages(ctx, sam.ID, f.space.ID, cedarGroup.ID, 0, 20); err == nil {
		t.Fatal("removed Sam read Cedar group")
	}
	if _, err := d.SpaceConversationMessages(ctx, sam.ID, f.space.ID, cedarDM.ID, 0, 20); err == nil {
		t.Fatal("removed Sam read Cedar DM")
	}
	if _, err := d.MessageAttachmentDownload(ctx, sam.ID, f.space.ID, attID); err == nil {
		t.Fatal("removed Sam downloaded Cedar attachment")
	}
	// Pine DM still accessible for Sam.
	pineMsgs, err := d.SpaceConversationMessages(ctx, sam.ID, pine.ID, pineDM.ID, 0, 20)
	if err != nil || len(pineMsgs) != 1 {
		t.Fatalf("Sam lost Pine DM: %+v %v", pineMsgs, err)
	}
	if _, _, err := d.CreateSpaceConversationMessageWithReferencesAndClientNonce(
		ctx, sam.ID, pine.ID, pineDM.ID, plainSpans("still in pine"), nil, nil, "", "nonce-sam-pine",
	); err != nil {
		t.Fatalf("Sam could not write in Pine DM: %v", err)
	}
}
