package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

type revokingStore struct {
	LibraryObjectStore
	afterRead func()
}

type revokingBody struct {
	io.ReadCloser
	callback func()
}

func (s *revokingStore) Open(ctx context.Context, key string) (io.ReadCloser, LibraryObjectMetadata, error) {
	source, meta, err := s.LibraryObjectStore.Open(ctx, key)
	if err != nil {
		return nil, meta, err
	}
	return &revokingBody{source, s.afterRead}, meta, nil
}

func (r *revokingBody) Read(buf []byte) (int, error) {
	n, err := r.ReadCloser.Read(buf)
	if n > 0 && r.callback != nil {
		r.callback()
	}
	return n, err
}

func TestLiveRevocationWhileReadingNamedGrantAndGroupAttachment(t *testing.T) {
	t.Setenv("MISTY_SOCIAL", "1")
	t.Setenv("MISTY_PERSONAL_LIBRARY", "1")
	t.Setenv("MISTY_LIBRARY_LINKS", "1")
	f := newArtifactFixture(t, "revocation")
	store := &revokingStore{LibraryObjectStore: f.store}
	f.artifacts.Store = store
	f.artifacts.MountPersonalLibrary(f.router, "")
	NewSocialService(f.database, nil).MountGlobalChats(f.router, "", store)
	ctx, d, owner, member := f.ctx, f.database, f.owner.id, f.member.id
	text := strings.Repeat("private ", 100000)
	meta := LibraryObjectMetadata{ByteSize: int64(len(text)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(text))), MIMEType: "text/plain"}
	key := db.NewArtifactObjectKey()
	if err := store.Put(ctx, key, strings.NewReader(text), meta); err != nil {
		t.Fatal(err)
	}
	file, err := d.SavePersonalArtifact(ctx, owner, db.PersonalArtifactInput{ID: "art_" + uuid.NewString(), Name: "Draft.txt", MIME: meta.MIMEType, Size: meta.ByteSize, ObjectKey: key, SHA256: meta.SHA256, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := d.CreateLibraryGrant(ctx, owner, file.ID, member, 1)
	if err != nil {
		t.Fatal(err)
	}
	link := "/library/shared/" + grant.ID + "/content"
	if result := f.call(f.member, "GET", link, nil); result.Code != 200 || result.Body.Len() != len(text) {
		t.Fatalf("authorized download: %d %d", result.Code, result.Body.Len())
	}
	store.afterRead = func() {
		if err := d.RevokeLibraryGrant(ctx, owner, grant.ID); err != nil {
			t.Fatal(err)
		}
	}
	if result := f.call(f.member, "GET", link, nil); result.Code != 404 || strings.Contains(result.Body.String(), "private ") || result.Header().Get("Content-Disposition") != "" {
		t.Fatalf("revoked before first byte: %d %d", result.Code, result.Body.Len())
	}
	for _, person := range []artifactTestPerson{f.member, f.outsider} {
		u, err := d.GetUserByID(person.id)
		if err != nil {
			t.Fatal(err)
		}
		if err = d.RequestFriend(ctx, owner, u.Username); err != nil {
			t.Fatal(err)
		}
		if err = d.RespondFriend(ctx, u.ID, owner, true); err != nil {
			t.Fatal(err)
		}
	}
	group, err := d.CreateGlobalChat(ctx, owner, db.GlobalChatInput{UserIDs: []string{member, f.outsider.id}, ShareHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	message, err := d.SendGlobalMessage(ctx, owner, group.ID, db.GlobalMessageInput{ClientNonce: "upload", Attachments: []db.GlobalAttachmentInput{{ID: file.ID, Version: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	url := "/dms/" + group.ID + "/attachments/" + message.Attachments[0].ID
	reads := 0
	store.afterRead = func() {
		reads++
		if reads == 2 {
			if err := d.LeaveGlobalChat(ctx, member, group.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	result := f.call(f.member, "GET", url, nil)
	if result.Code != 200 || result.Body.Len() == 0 || result.Body.Len() >= len(text) || !strings.HasPrefix(text, result.Body.String()) {
		t.Fatalf("departure didn't interrupt transfer: %d %d", result.Code, result.Body.Len())
	}
	if got := f.call(f.member, "GET", url, nil); got.Code != 404 {
		t.Fatalf("departed user retried: %d", got.Code)
	}
	store.afterRead = nil
	if got := f.call(f.outsider, "GET", url, nil); got.Code != 200 || got.Body.Len() != len(text) {
		t.Fatalf("remaining member lost the file: %d %d", got.Code, got.Body.Len())
	}
}
