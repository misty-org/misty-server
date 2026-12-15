package db

import (
	"errors"
	"sort"
	"testing"

	"github.com/lib/pq"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func portraitSlots(t *testing.T, d *Database, owner, space string, total int) map[string]int {
	t.Helper()
	members, err := d.SpaceMembers(t.Context(), owner, space)
	if err != nil || len(members) != total {
		t.Fatalf("got %d members, want %d: %v", len(members), total, err)
	}
	slots := map[string]int{}
	used := map[int]bool{}
	for _, m := range members {
		if m.PortraitSlot == nil {
			continue
		}
		slot := *m.PortraitSlot
		if slot < 0 || slot >= 64 || used[slot] {
			t.Fatalf("invalid or duplicate slot %d", slot)
		}
		used[slot] = true
		slots[m.UserID] = slot
	}
	if len(slots) != min(64, total) {
		t.Fatalf("assigned %d slots for %d members", len(slots), total)
	}
	return slots
}

func TestSpacePortraitSlotsSerializeRedemptionAndApproval(t *testing.T) {
	checkPortraitAdmission(t, false)
}

func TestSpacePortraitSlotsRuntimeRole(t *testing.T) {
	checkPortraitAdmission(t, true)
}

func checkPortraitAdmission(t *testing.T, runtimeRole bool) {
	admin := openTestDatabase(t)
	d := admin
	if runtimeRole {
		d = openRuntimeRoleDatabase(t, admin)
	}
	t.Setenv("MISTY_SPACE_LEVELS", "unlimited")
	ctx := t.Context()
	users := newPeople(t, admin, "slot", 3)
	owner, john, leo := users[0], users[1], users[2]
	s := createTestSpace(t, d, ctx, owner.ID, "Portraits")
	if _, err := d.SetSpaceSecurity(ctx, owner.ID, s.ID, SpaceSecurity{ApproveJoins: true}); err != nil {
		t.Fatal(err)
	}
	invite, err := d.InviteUsernameToSpaceWithToken(ctx, owner.ID, s.ID, john.Username, "pending-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.RespondToSpaceInvite(ctx, john.ID, invite.ID, true); !errors.Is(err, ErrSpaceJoinPending) {
		t.Fatal(err)
	}
	if _, err = d.SetSpaceSecurity(ctx, owner.ID, s.ID, SpaceSecurity{}); err != nil {
		t.Fatal(err)
	}
	if _, err = d.InviteToSpaceWithToken(ctx, owner.ID, s.ID, leo.Email, "token"); err != nil {
		t.Fatal(err)
	}
	// Bypass the Go handlers to exercise SQL writers on old deployments too.
	exec(t, admin, `WITH people AS (
		INSERT INTO users(id,email,password_hash,license_id,username)
		SELECT gen_random_uuid()::text,'slotbulk'||n||'@example.com',u.password_hash,u.license_id,'slotbulk'||n
		FROM users u CROSS JOIN generate_series(1,62) n WHERE u.id=$1 RETURNING id
	) INSERT INTO space_members(space_id,user_id,role,portrait_slot)
	SELECT $2,id,'member',0 FROM people`, owner.ID, s.ID)
	before := portraitSlots(t, d, owner.ID, s.ID, 63)
	if _, err = d.TestingInviteToSpace(ctx, owner.ID, s.ID, "overflow@example.com"); !errors.Is(err, ErrSpacePeopleLimit) {
		t.Fatalf("reserved seat: %v", err)
	}
	approve := func() error { return d.DecideSpaceJoin(ctx, owner.ID, s.ID, john.ID, true) }
	accept := func() error { _, e := d.RespondToSpaceInviteToken(ctx, leo.ID, "token", true); return e }
	start := make(chan struct{})
	result := make(chan error, 2)
	for _, join := range []func() error{approve, accept} {
		go func() { <-start; result <- join() }()
	}
	close(start)
	wins := 0
	for range 2 {
		if err = <-result; err == nil {
			wins++
		} else if !errors.Is(err, ErrSpacePeopleLimit) {
			t.Fatalf("concurrent admission: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("admitted %d people to one seat", wins)
	}
	full := portraitSlots(t, d, owner.ID, s.ID, 64)
	loser, retry := leo, accept
	if _, ok := full[leo.ID]; ok {
		loser, retry = john, approve
	}
	if _, err = admin.Conn.Exec(`INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, s.ID, loser.ID); err == nil {
		t.Fatal("raw 65th insert succeeded")
	} else {
		var pg *pq.Error
		if !errors.As(err, &pg) || pg.Constraint != "space_members_human_limit" {
			t.Fatal(err)
		}
	}
	for user, slot := range before {
		if full[user] != slot {
			t.Fatal("existing portrait moved")
		}
		if slot == 7 {
			if err = d.LeaveSpace(ctx, user, s.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = retry(); err != nil {
		t.Fatalf("losing request was consumed: %v", err)
	}
	if got := portraitSlots(t, d, owner.ID, s.ID, 64)[loser.ID]; got != 7 {
		t.Fatalf("reused slot = %d", got)
	}
}

func TestSpacePortraitSlotsLegacyOverflow(t *testing.T) {
	f := newRolesFixture(t, "legacy-slot")
	d, ctx, s, o := f.database, f.ctx, f.space.ID, f.owner.ID
	t.Setenv("MISTY_SPACE_LEVELS", "unlimited")
	ids := adminBulkMembers(t, d, s, f.rest.ID, 63)
	sort.Strings(ids)
	slots := portraitSlots(t, d, o, s, 66)
	for index, id := range ids {
		slot, ok := slots[id]
		if (index < 61) != ok || (ok && slot != index+3) {
			t.Fatalf("legacy rank %d assigned %d, %v", index, slot, ok)
		}
	}
	for i := 0; i < 2; i++ {
		if err := d.LeaveSpace(ctx, ids[i], s); err != nil {
			t.Fatal(err)
		}
		if assigned := portraitSlots(t, d, o, s, 65-i); assigned[ids[61+i]] != i+3 {
			t.Fatal("vacated portrait did not reach next member")
		}
		if _, err := d.TestingInviteToSpace(ctx, o, s, "extra@example.com"); !errors.Is(err, ErrSpacePeopleLimit) {
			t.Fatalf("overflow invitation = %v", err)
		}
	}
}

func TestSpacePortraitSlotsRespectReducedLimits(t *testing.T) {
	d := openTestDatabase(t)
	ctx := t.Context()
	t.Setenv("MISTY_SPACE_LEVELS", "unlimited")
	users := newPeople(t, d, "limitslot", 3)
	o, a, b := users[0], users[1], users[2]
	s := createTestSpace(t, d, ctx, o.ID, "Downgrade")
	first, err := d.TestingInviteToSpace(ctx, o.ID, s.ID, a.Email)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.TestingInviteToSpace(ctx, o.ID, s.ID, b.Email)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.SetAccountLimits(ctx, o.ID, AccountLimits{SpaceMembers: limit(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err = d.RefreshSpaceInvitation(ctx, o.ID, s.ID, first.ID, "rotated"); err != nil {
		t.Fatalf("active reservation: %v", err)
	}
	exec(t, d, `UPDATE space_invitations SET expires_at=NOW()-interval '1 minute' WHERE id=$1`, second.ID)
	if _, err = d.RefreshSpaceInvitation(ctx, o.ID, s.ID, second.ID, "expired"); !errors.Is(err, ErrSpacePeopleLimit) {
		t.Fatalf("expired reservation: %v", err)
	}
	if _, err = d.RespondToSpaceInvite(ctx, a.ID, first.ID, true); !errors.Is(err, ErrSpacePeopleLimit) {
		t.Fatalf("account check: %v", err)
	}
	if err = d.SetAccountLimits(ctx, o.ID, AccountLimits{}); err != nil {
		t.Fatal(err)
	}
	if _, err = d.RespondToSpaceInvite(ctx, a.ID, first.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = d.RefreshSpaceInvitation(ctx, o.ID, s.ID, second.ID, "available"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MISTY_SPACE_LEVELS", testSpaceLevels)
	if _, err = d.RespondToSpaceInvite(ctx, b.ID, second.ID, true); !errors.Is(err, ErrSpacePeopleLimit) {
		t.Fatalf("level check: %v", err)
	}
	portraitSlots(t, d, o.ID, s.ID, 2)
	other := createTestSpace(t, d, ctx, a.ID, "Separate")
	if got := portraitSlots(t, d, a.ID, other.ID, 1)[a.ID]; got != 0 {
		t.Fatalf("other Space owner slot = %d", got)
	}
	if got := portraitSlots(t, d, o.ID, s.ID, 2)[a.ID]; got != 1 {
		t.Fatalf("original Space slot = %d", got)
	}
}
