package db

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestLibraryGrantExpiryOwnerOnlyLegacyAndRetiredSlot(t *testing.T) {
	f := newArtifactsFixture(t, "expired")
	d, ctx := f.database, f.ctx
	owner, recipient := f.stranger.ID, f.crew.ID
	a, err := d.SavePersonalArtifact(ctx, owner, personalInput(newArtifactID(), 1, "expires"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := d.CreateExpiringLibraryGrant(ctx, owner, a.ID, recipient, 1, 3600)
	if err != nil || first.ExpiresAt == nil || first.ExpiresAt.Location() != time.UTC || first.ExpiresAt.Sub(first.Created) < time.Hour {
		t.Fatal(first, err)
	}
	if _, err := d.CreateExpiringLibraryGrant(ctx, owner, a.ID, recipient, 1, 86400); !errors.Is(err, ErrLibraryConflict) {
		t.Fatal("duplicate extension", err)
	}
	if _, err := d.CreateLibraryGrant(ctx, owner, a.ID, recipient, 1); !errors.Is(err, ErrLibraryConflict) {
		t.Fatal("old client removed expiry", err)
	}
	before, err := d.SharedLibraryContent(ctx, recipient, first.ID)
	if err != nil || before.ExpiresAt == nil || !before.ExpiresAt.Equal(*first.ExpiresAt) {
		t.Fatal("deadline changed on duplicate", err)
	}
	for _, actor := range []string{recipient, f.owner.ID} {
		if _, err := d.UpdateLibraryGrantExpiry(ctx, actor, first.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal("non-owner", err)
		}
	}
	for _, ttl := range []int64{86400, 604800, 2592000, 0, 3600} {
		g, err := d.UpdateLibraryGrantExpiry(ctx, owner, first.ID, ttl)
		if err != nil || g.ID != first.ID || g.Pinned != true || g.Version != 1 || (g.ExpiresAt == nil) != (ttl == 0) {
			t.Fatal(ttl, g, err)
		}
		if ttl != 0 && g.ExpiresAt.Sub(g.Created) < time.Duration(ttl)*time.Second {
			t.Fatal("wrong ttl", ttl, g)
		}
	}
	// The pre-upgrade service predicate remains safe even in a long-running
	// transaction whose now() value predates expiry. No desktop clock is used.
	err = d.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE misty_app`); err != nil {
			return err
		}
		const legacy = `SELECT count(*) FROM personal_library_grants WHERE id=$1 AND revoked_at IS NULL`
		if countRows(t, tx, legacy, first.ID) != 1 {
			return fmt.Errorf("active grant hidden from old server")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE personal_library_grants SET expires_at=clock_timestamp()+interval '80 milliseconds' WHERE id=$1`, first.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_sleep(0.1)`); err != nil {
			return err
		}
		if countRows(t, tx, legacy, first.ID) != 0 {
			return fmt.Errorf("expired grant visible to old server")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.SharedLibraryContent(ctx, recipient, first.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("expired download", err)
	}
	for _, ttl := range []int64{3600, 0} {
		if _, err = d.UpdateLibraryGrantExpiry(ctx, owner, first.ID, ttl); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal("revived expired", err)
		}
	}
	if rows, err := d.LibraryGrants(ctx, owner, a.ID); err != nil || len(rows) != 0 {
		t.Fatal("issuer saw expired grant", err)
	}
	if rows, err := d.LibraryGrants(ctx, recipient, ""); err != nil || len(rows) != 0 {
		t.Fatal("recipient saw expired grant", err)
	}
	next, err := d.CreateExpiringLibraryGrant(ctx, owner, a.ID, recipient, 1, 3600)
	if err != nil || next.ID == first.ID || next.ExpiresAt == nil {
		t.Fatal("slot not retired", next, err)
	}
	if _, err = d.SharedLibraryContent(ctx, recipient, first.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("old id revived", err)
	}
	if err = d.RevokeLibraryGrant(ctx, owner, next.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.UpdateLibraryGrantExpiry(ctx, owner, next.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("revived revoked", err)
	}
	live, err := d.CreateLibraryGrant(ctx, owner, a.ID, recipient, 0)
	again, e := d.CreateLibraryGrant(ctx, owner, a.ID, recipient, 0)
	if err != nil || e != nil || live.ID != again.ID || again.ExpiresAt != nil {
		t.Fatal("legacy create changed", err, e)
	}
	if _, err = d.CreateExpiringLibraryGrant(ctx, owner, a.ID, recipient, 0, 3600); !errors.Is(err, ErrLibraryConflict) {
		t.Fatal("replaced active indefinite", err)
	}
}

func TestLibraryGrantExpiryConcurrentCreateRevokeAndBlock(t *testing.T) {
	f := newArtifactsFixture(t, "timed-race")
	d, ctx := f.database, f.ctx
	owner, recipient := f.owner.ID, f.crew.ID
	a, err := d.SavePersonalArtifact(ctx, owner, personalInput(newArtifactID(), 1, "race"))
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		g   LibraryGrant
		err error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for _, ttl := range []int64{3600, 86400} {
		go func() {
			<-start
			g, e := d.CreateExpiringLibraryGrant(ctx, owner, a.ID, recipient, 0, ttl)
			results <- outcome{g, e}
		}()
	}
	close(start)
	one, two := <-results, <-results
	if one.err != nil {
		one, two = two, one
	}
	if one.err != nil || one.g.ExpiresAt == nil || !errors.Is(two.err, ErrLibraryConflict) {
		t.Fatal("expected one new grant", one.err, two.err)
	}
	race := func(id string, revoke func() error) {
		t.Helper()
		change, denial := make(chan error, 1), make(chan error, 1)
		start := make(chan struct{})
		go func() { <-start; _, err := d.UpdateLibraryGrantExpiry(ctx, owner, id, 0); change <- err }()
		go func() { <-start; denial <- revoke() }()
		close(start)
		err, revoked := <-change, <-denial
		if revoked != nil || (err != nil && !errors.Is(err, ErrArtifactNotFound)) {
			t.Fatal("race", err, revoked)
		}
		if _, err := d.SharedLibraryContent(ctx, recipient, id); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal("survived revoke", err)
		}
	}
	race(one.g.ID, func() error { return d.RevokeLibraryGrant(ctx, owner, one.g.ID) })
	other, err := d.CreateExpiringLibraryGrant(ctx, owner, a.ID, recipient, 0, 3600)
	if err != nil {
		t.Fatal(err)
	}
	race(other.ID, func() error { return d.Block(ctx, recipient, owner) })
	if err = d.Unblock(ctx, recipient, owner); err != nil {
		t.Fatal(err)
	}
	if _, err = d.UpdateLibraryGrantExpiry(ctx, owner, other.ID, 3600); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("unblock restored grant", err)
	}
}
