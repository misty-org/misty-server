package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAdminOwnershipWaitsForUploadsInFlight(t *testing.T) {
	f := newUploadFixture(t, "admin_transfer")
	join(t, f.database, f.ctx, f.owner.ID, f.space.ID, f.guest)
	f.upload(t, "held", "c", 100)
	if err := f.database.TransferSpaceOwnership(f.ctx, f.owner.ID, f.space.ID, f.guest.ID); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("transferring with an upload in flight = %v, want ErrSpaceConflict", err)
	}
	space, err := f.database.SpaceByID(f.ctx, f.owner.ID, f.space.ID)
	if err != nil || space.OwnerUserID != f.owner.ID {
		t.Fatalf("the Space after a refused transfer = %#v, %v", space, err)
	}
	if got := text(t, f.database, `SELECT role FROM space_members WHERE space_id=$1 AND user_id=$2`, f.space.ID, f.guest.ID); got != "member" {
		t.Fatalf("the guest's role = %q, want member", got)
	}
}

func TestAdminSpacePurgesComeInBoundedBatches(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	owner, err := database.CreateUser("admin-purge-batches@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	active := createTestSpace(t, database, ctx, owner.ID, "Still here")
	for range 12 {
		space := createTestSpace(t, database, ctx, owner.ID, "Going")
		exec(t, database, `UPDATE spaces SET lifecycle_state='pending_deletion',deletion_requested_at=NOW()-INTERVAL '31 days',
			permanent_delete_after=NOW()-INTERVAL '1 day' WHERE id=$1`, space.ID)
	}
	for limit, want := range map[int]int{0: 10, 101: 10, 100: 12, 5: 5} {
		ids, err := database.DueSpacePurges(ctx, limit)
		if err != nil || len(ids) != want {
			t.Fatalf("DueSpacePurges(%d) = %d ids, %v, want %d", limit, len(ids), err, want)
		}
		for _, id := range ids {
			if id == active.ID {
				t.Fatal("an active Space was listed for purging")
			}
		}
	}
	if err := database.DeleteSpaceData(ctx, active.ID); err != nil {
		t.Fatalf("DeleteSpaceData(active) = %v", err)
	}
	if got := count(t, database, `SELECT count(*) FROM spaces WHERE id=$1 AND lifecycle_state='active'`, active.ID); got != 1 {
		t.Fatalf("the active Space after a purge call = %d rows, want it kept", got)
	}
}

func TestAdminExpiredSpaceDataPurgesAThousandAtATimeByDefault(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("admin-purge-default@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, database, `INSERT INTO realtime_tickets(token_hash,user_id,after_cursor,expires_at)
		SELECT 'admin-'||g,$1,0,now()-interval '1 minute' FROM generate_series(1,1200) g`, user.ID)
	exec(t, database, `INSERT INTO realtime_tickets(token_hash,user_id,after_cursor,expires_at) VALUES('admin-live',$1,0,now()+interval '1 hour')`, user.ID)
	for _, step := range []struct {
		limit int
		want  int64
	}{{0, 1000}, {9999, 200}, {0, 0}} {
		if n, err := database.PurgeExpiredSpaceData(ctx, step.limit); err != nil || n != step.want {
			t.Fatalf("PurgeExpiredSpaceData(%d) = %d, %v, want %d", step.limit, n, err, step.want)
		}
	}
	if got := count(t, database, `SELECT count(*) FROM realtime_tickets WHERE user_id=$1`, user.ID); got != 1 {
		t.Fatalf("tickets left = %d, want the live one", got)
	}
}

func TestAdminSwappingAnIntegrationsAccessSignalsItsRooms(t *testing.T) {
	f := newRolesFixture(t, "admin-integration-swap")
	_, hash := newIntegrationToken(t)
	if _, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID,
		SpaceIntegrationInput{Name: "Bot", Avatar: json.RawMessage(`{"emoji":{"nested":true}}`), Access: []string{"rooms.read"}}, hash); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a nested avatar = %v, want ErrSpaceInvalid", err)
	}
	created, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID,
		SpaceIntegrationInput{Name: "Bot", Access: []string{"rooms.read"}}, hash)
	if err != nil {
		t.Fatal(err)
	}
	signals := controlSignals(t, f.database.DSN)
	swapped, err := f.database.UpdateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID, created.ID,
		SpaceIntegrationPatch{Access: []string{"rooms.write"}, SetAccess: true})
	if err != nil || len(swapped.Access) != 1 || swapped.Access[0] != "rooms.write" {
		t.Fatalf("swapped integration = %#v, %v", swapped, err)
	}
	if got := signals(time.Second); len(got) != 1 || got[0] != CollabSignalIntegrationChanged {
		t.Fatalf("swapping read for write signalled %v, want one change", got)
	}
}
