package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestMemoryV2T25PrivateOwnerIsolationAndLifecycle(t *testing.T) {
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("alex_m25", "alex_m25@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	sam, err := d.CreateUserWithUsername("sam_m25", "sam_m25@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetServerIDForTesting(ctx, "srv_mem_s1"); err != nil {
		t.Fatal(err)
	}

	const text = "Prefer concise diffs"
	item, created, err := d.CreateOwnerMemoryItem(ctx, alex.ID, db.CreateOwnerMemoryItemInput{
		ID:        "omem_25",
		Title:     "Review style",
		Body:      text,
		SourceRef: "chat:local:turn-1",
	})
	if err != nil || !created || item.Visibility != "private" || item.ServerID != "srv_mem_s1" {
		t.Fatalf("CreateOwnerMemoryItem = (%+v, %v, %v)", item, created, err)
	}

	// Owner recalls active private memory as plain text.
	listed, err := d.ListOwnerMemoryItems(ctx, alex.ID, db.ListOwnerMemoryFilter{})
	if err != nil || len(listed) != 1 || listed[0].ID != "omem_25" || listed[0].Body != text {
		t.Fatalf("Alex ListOwnerMemoryItems = (%+v, %v)", listed, err)
	}
	// Sam gets nothing and cannot fetch Alex's item.
	samList, err := d.ListOwnerMemoryItems(ctx, sam.ID, db.ListOwnerMemoryFilter{})
	if err != nil || len(samList) != 0 {
		t.Fatalf("Sam ListOwnerMemoryItems = (%d, %v), want 0", len(samList), err)
	}
	if _, err := d.GetOwnerMemoryItem(ctx, sam.ID, "omem_25"); !errors.Is(err, db.ErrMemoryNotFound) {
		t.Fatalf("Sam GetOwnerMemoryItem err = %v, want ErrMemoryNotFound", err)
	}

	// Server S2 gets nothing for Alex.
	if err := d.SetServerIDForTesting(ctx, "srv_mem_s2"); err != nil {
		t.Fatal(err)
	}
	s2List, err := d.ListOwnerMemoryItems(ctx, alex.ID, db.ListOwnerMemoryFilter{})
	if err != nil || len(s2List) != 0 {
		t.Fatalf("S2 ListOwnerMemoryItems = (%d, %v), want 0", len(s2List), err)
	}

	// Switch back to S1 and verify expiry, supersession, and soft-delete exclusion.
	if err := d.SetServerIDForTesting(ctx, "srv_mem_s1"); err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := d.UpdateOwnerMemoryItem(ctx, alex.ID, "omem_25", db.UpdateOwnerMemoryItemInput{
		ExpiresAt:        &past,
		ExpectedRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	activeAfterExpiry, err := d.ListOwnerMemoryItems(ctx, alex.ID, db.ListOwnerMemoryFilter{})
	if err != nil || len(activeAfterExpiry) != 0 {
		t.Fatalf("expired item should be excluded by default, got %d", len(activeAfterExpiry))
	}
	if _, err := d.UpdateOwnerMemoryItem(ctx, alex.ID, "omem_25", db.UpdateOwnerMemoryItemInput{
		ClearExpiresAt:   true,
		ExpectedRevision: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteOwnerMemoryItem(ctx, alex.ID, "omem_25"); err != nil {
		t.Fatal(err)
	}
	activeAfterDelete, err := d.ListOwnerMemoryItems(ctx, alex.ID, db.ListOwnerMemoryFilter{})
	if err != nil || len(activeAfterDelete) != 0 {
		t.Fatalf("deleted item should be excluded by default, got %d", len(activeAfterDelete))
	}
}

func TestMemoryV2T26AndT27SpacePublicationsSupersedeWithdrawAndRemoval(t *testing.T) {
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("alex_m26", "alex_m26@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	jo, err := d.CreateUserWithUsername("jo_m26", "jo_m26@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := d.CreateUserWithUsername("sam_m26", "sam_m26@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	space, err := d.TestingCreateSpace(ctx, alex.ID, "Release Space")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := d.TestingInviteToSpace(ctx, alex.ID, space.ID, jo.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RespondToSpaceInvite(ctx, jo.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}

	// T26: Alex publishes reviewed decision with opaque source_ref.
	pub1, err := d.PublishSpaceMemory(ctx, alex.ID, db.CreateSpaceMemoryPublicationInput{
		SpaceID:   space.ID,
		Title:     "Release color decision",
		Body:      "Release color is teal",
		SourceRef: "decision:release-color-v1",
	})
	if err != nil || pub1.Revision != 1 || pub1.PublishedBy != alex.ID {
		t.Fatalf("PublishSpaceMemory = (%+v, %v)", pub1, err)
	}

	// Jo recalls ONLY the reviewed decision + citation.
	joHits, err := d.ListSpaceMemoryPublications(ctx, jo.ID, space.ID, db.ListSpaceMemoryPublicationsFilter{Query: "teal"})
	if err != nil || len(joHits) != 1 || joHits[0].Body != "Release color is teal" || joHits[0].SourceRef != "decision:release-color-v1" {
		t.Fatalf("Jo search = (%+v, %v)", joHits, err)
	}

	// Outsider is denied.
	if _, err := d.ListSpaceMemoryPublications(ctx, outsider.ID, space.ID, db.ListSpaceMemoryPublicationsFilter{}); err == nil {
		t.Fatal("outsider ListSpaceMemoryPublications succeeded, want error")
	}

	// T27: Correct teal -> amber supersedes prior publication.
	newBody := "Release color is amber"
	pub2, err := d.UpdateSpaceMemoryPublication(ctx, alex.ID, space.ID, pub1.ID, db.UpdateSpaceMemoryPublicationInput{
		Body:      &newBody,
		Supersede: true,
	})
	if err != nil || pub2.ID == pub1.ID || pub2.Revision != 2 || pub2.Body != "Release color is amber" {
		t.Fatalf("UpdateSpaceMemoryPublication = (%+v, %v)", pub2, err)
	}

	// Current recall returns ONLY amber, not teal.
	tealHits, err := d.ListSpaceMemoryPublications(ctx, jo.ID, space.ID, db.ListSpaceMemoryPublicationsFilter{Query: "teal"})
	if err != nil || len(tealHits) != 0 {
		t.Fatalf("superseded teal still returned: %+v (%v)", tealHits, err)
	}
	amberHits, err := d.ListSpaceMemoryPublications(ctx, jo.ID, space.ID, db.ListSpaceMemoryPublicationsFilter{Query: "amber"})
	if err != nil || len(amberHits) != 1 || amberHits[0].ID != pub2.ID {
		t.Fatalf("active amber search = (%+v, %v)", amberHits, err)
	}

	// Withdraw removes from recall and records space_memory.withdrawn event visible to members.
	withdrawn, err := d.WithdrawSpaceMemoryPublication(ctx, alex.ID, space.ID, pub2.ID)
	if err != nil || withdrawn.WithdrawnAt == nil {
		t.Fatalf("WithdrawSpaceMemoryPublication = (%+v, %v)", withdrawn, err)
	}
	afterWithdraw, err := d.ListSpaceMemoryPublications(ctx, jo.ID, space.ID, db.ListSpaceMemoryPublicationsFilter{})
	if err != nil || len(afterWithdraw) != 0 {
		t.Fatalf("withdrawn publication still returned: %+v (%v)", afterWithdraw, err)
	}
	replay, err := d.SpaceEventsReplay(ctx, jo.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	sawWithdrawnEvent := false
	for _, ev := range append(replay.Events, replay.Recent...) {
		if ev.EventType == "space_memory.withdrawn" && ev.EntityID == pub2.ID {
			sawWithdrawnEvent = true
			break
		}
	}
	if !sawWithdrawnEvent {
		t.Fatalf("expected space_memory.withdrawn realtime event in SpaceEventsReplay, got %d events / %d recent", len(replay.Events), len(replay.Recent))
	}

	// Member removal immediately revokes access.
	if err := d.RemoveSpaceMember(ctx, alex.ID, space.ID, jo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ListSpaceMemoryPublications(ctx, jo.ID, space.ID, db.ListSpaceMemoryPublicationsFilter{}); err == nil {
		t.Fatal("removed member ListSpaceMemoryPublications succeeded, want error")
	}
}

func TestMemoryV2T28ImportIdempotency(t *testing.T) {
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("alex_m28", "alex_m28@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	// Duplicate source_ref import creates exactly 1 record.
	first, created1, err := d.CreateOwnerMemoryItem(ctx, alex.ID, db.CreateOwnerMemoryItemInput{
		Title:     "notes.md",
		Body:      "# Workspace notes\n\nImported once.",
		SourceRef: "workspace:ws1:.misty/memory/notes.md",
	})
	if err != nil || !created1 {
		t.Fatalf("first import = (%+v, %v, %v)", first, created1, err)
	}
	second, created2, err := d.CreateOwnerMemoryItem(ctx, alex.ID, db.CreateOwnerMemoryItemInput{
		Title:     "notes.md",
		Body:      "# Workspace notes\n\nImported once.",
		SourceRef: "workspace:ws1:.misty/memory/notes.md",
	})
	if err != nil || created2 || second.ID != first.ID {
		t.Fatalf("duplicate import = (%+v, %v, %v), want existing %s", second, created2, err, first.ID)
	}
	items, err := d.ListOwnerMemoryItems(ctx, alex.ID, db.ListOwnerMemoryFilter{})
	if err != nil || len(items) != 1 {
		t.Fatalf("expected 1 deduplicated item, got %d (%v)", len(items), err)
	}
}
