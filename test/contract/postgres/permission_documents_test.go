package db

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func TestWhoChangesASpacesDocuments(t *testing.T) {
	f := newRolesFixture(t, "documents-space")
	docs, err := f.database.PermissionDocuments(f.ctx, f.crew.ID, f.space.ID)
	if err != nil || len(docs) != 4 {
		t.Fatalf("the documents = %d, %v", len(docs), err)
	}
	for _, doc := range docs {
		if doc.CanEdit || doc.Revision != 0 || doc.SpaceID != f.space.ID || !strings.Contains(doc.Text, f.space.Name) {
			t.Errorf("%s = %+v", doc.Page, doc)
		}
	}
	rules := json.RawMessage(`{"read":"ask"}`)
	if _, err := f.database.ChangePermissionDocument(f.ctx, f.crew.ID, f.space.ID, agentrules.Tasks, 0, rules); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member without the permission changed it: %v", err)
	}
	role := f.role(t, "Rule makers", PermissionAgentRulesManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	doc, err := f.database.ChangePermissionDocument(f.ctx, f.crew.ID, f.space.ID, agentrules.Tasks, 0, rules)
	if err != nil || doc.Revision != 1 || !doc.CanEdit || !strings.Contains(doc.Text, "Read: Ask first") || doc.Version == docs[1].Version {
		t.Fatalf("the changed document = %+v, %v", doc, err)
	}
	if doc, err = f.database.ChangePermissionDocument(f.ctx, f.owner.ID, f.space.ID, agentrules.Tasks, 0, rules); !errors.Is(err, ErrOwnerSyncConflict) || doc == nil || doc.Revision != 1 {
		t.Fatalf("a change to an old one = %+v, %v", doc, err)
	}
	if _, err := f.database.ChangePermissionDocument(f.ctx, f.owner.ID, f.space.ID, agentrules.MyWork, 0, rules); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("a Space has a document for the owner's own page: %v", err)
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_events WHERE space_id=$1 AND event_type='permissions' AND entity_id='tasks'`, f.space.ID); n != 1 {
		t.Fatalf("%d events, want 1", n)
	}
}

func TestOwnDocumentsAreSigned(t *testing.T) {
	f := newRolesFixture(t, "documents-own")
	device := f.signingDevice(t, f.crew, memoryDevice)
	page, _ := agentrules.FindPage(agentrules.Calendar)
	change := func(key *ecdsa.PrivateKey, revision int64, edit func(*agentrules.Rules)) (*PermissionDocument, error) {
		rules := page.Defaults(true)
		edit(&rules)
		raw, err := json.Marshal(rules)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := OwnDocumentPayload(page.ID, revision+1, raw)
		if err != nil {
			t.Fatal(err)
		}
		signature := ""
		if key != nil {
			if signature, err = security.SignRecord(key, security.DomainPermissions, payload, revision+1, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return f.database.ChangeOwnDocument(f.ctx, f.crew.ID, page.ID, OwnDocumentChange{Revision: revision, Rules: raw, Signature: signature, SignedByDeviceID: device.id})
	}
	stricter := func(rules *agentrules.Rules) { rules.Change["plan"] = agentrules.No }
	looser := func(rules *agentrules.Rules) { rules.ShareOutside = agentrules.Yes }
	if _, err := change(nil, 0, stricter); err == nil {
		t.Fatal("an unsigned document was kept")
	}
	if _, err := change(device.background, 0, looser); err == nil {
		t.Fatal("the computer let agents do more without its owner")
	}
	if doc, err := change(device.background, 0, stricter); err != nil || doc.Revision != 1 || doc.Signature == "" || doc.SignedByDeviceID != device.id {
		t.Fatalf("a stricter document = %+v, %v", doc, err)
	}
	if doc, err := change(device.present, 0, looser); !errors.Is(err, ErrOwnerSyncConflict) || doc == nil || doc.Revision != 1 {
		t.Fatalf("a change to an old one = %+v, %v", doc, err)
	}
	if doc, err := change(device.present, 1, looser); err != nil || doc.Revision != 2 {
		t.Fatalf("a looser document with a fingerprint = %+v, %v", doc, err)
	}
	docs, err := f.database.OwnPermissionDocuments(f.ctx, f.crew.ID)
	if err != nil || len(docs) != 10 {
		t.Fatalf("own documents = %d, %v", len(docs), err)
	}
	if others, err := f.database.OwnPermissionDocuments(f.ctx, f.rest.ID); err != nil || others[6].Revision != 0 {
		t.Fatalf("someone else's calendar document = %+v, %v", others[6], err)
	}
	// Rules that leave something out can't be signed, because a new default would change what was agreed to.
	if _, err := f.database.ChangeOwnDocument(f.ctx, f.crew.ID, page.ID, OwnDocumentChange{Revision: 2, Rules: json.RawMessage(`{"read":"no"}`), Signature: "x", SignedByDeviceID: device.id}); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("a document with parts missing = %v", err)
	}
}
