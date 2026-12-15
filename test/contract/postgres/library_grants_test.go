package db

import (
	"errors"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"testing"
)

func TestLibraryGrantsNamedPinnedLiveAndRevoked(t *testing.T) {
	f := newArtifactsFixture(t, "links")
	actor, leo := f.stranger.ID, f.crew.ID
	first := personalInput(newArtifactID(), 1, "original")
	if _, err := f.database.SavePersonalArtifact(f.ctx, actor, first); err != nil {
		t.Fatal(err)
	}
	live, err := f.database.CreateLibraryGrant(f.ctx, actor, first.ID, leo, 0)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := f.database.CreateLibraryGrant(f.ctx, actor, first.ID, leo, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateLibraryGrant(f.ctx, leo, first.ID, f.owner.ID, 1); err == nil {
		t.Fatal("recipient shared source")
	}
	if _, err := f.database.SharedLibraryContent(f.ctx, f.owner.ID, pinned.ID); err == nil {
		t.Fatal("guessed grant")
	}
	if _, err := f.database.SavePersonalArtifact(f.ctx, actor, personalInput(first.ID, 2, "future")); err != nil {
		t.Fatal(err)
	}
	if g, err := f.database.SharedLibraryContent(f.ctx, leo, pinned.ID); err != nil || g.Version != 1 || !g.Pinned {
		t.Fatal(g, err)
	}
	if g, err := f.database.SharedLibraryContent(f.ctx, leo, live.ID); err != nil || g.Version != 2 || g.Pinned {
		t.Fatal(g, err)
	}
	if err := f.database.RevokeLibraryGrant(f.ctx, leo, pinned.ID); err == nil {
		t.Fatal("recipient changed owner grants")
	}
	if err := f.database.RevokeLibraryGrant(f.ctx, actor, pinned.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SharedLibraryContent(f.ctx, leo, pinned.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal(err)
	}
	if rows, err := f.database.LibraryGrants(f.ctx, leo, ""); err != nil || len(rows) != 1 || rows[0].ID != live.ID {
		t.Fatal(rows, err)
	}
	if err := f.database.Block(f.ctx, leo, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateLibraryGrant(f.ctx, actor, first.ID, leo, 1); err == nil {
		t.Fatal("blocked grant")
	}
	if err := f.database.Unblock(f.ctx, leo, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SharedLibraryContent(f.ctx, leo, live.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal(err)
	}
}

func TestLibraryGrantsCreatedConcurrentlyWithBlockStayRevoked(t *testing.T) {
	f := newArtifactsFixture(t, "grant-block")
	d, ctx := f.database, f.ctx
	owner, recipient := f.owner.ID, f.crew.ID
	a, err := d.SavePersonalArtifact(ctx, owner, personalInput(newArtifactID(), 1, "test"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		start := make(chan struct{})
		blocked, created := make(chan error, 1), make(chan error, 1)
		go func() { <-start; blocked <- d.Block(ctx, recipient, owner) }()
		go func() { <-start; _, err := d.CreateLibraryGrant(ctx, owner, a.ID, recipient, 0); created <- err }()
		close(start)
		if err := <-blocked; err != nil {
			t.Fatal(err)
		}
		if err := <-created; err != nil && !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal(err)
		}
		if err := d.Unblock(ctx, recipient, owner); err != nil {
			t.Fatal(err)
		}
		if grants, err := d.LibraryGrants(ctx, recipient, ""); err != nil || len(grants) != 0 {
			t.Fatalf("concurrent grant outlived block: %v", err)
		}
	}
}
