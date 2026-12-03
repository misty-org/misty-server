package db

import (
	"errors"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/collab"
	"github.com/misty-org/misty-server/internal/collab/history"
)

func TestCollabHistoryKeepsVersionsInOrderAndRejectsDamage(t *testing.T) {
	f := newRolesFixture(t, "collab-history")
	store := f.database.CollabStore()
	defer store.Close()
	room, err := store.CreateRoom(f.ctx, f.space.ID, "history", collab.Options{History: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateRoom(f.ctx, f.space.ID, "other", collab.Options{History: true})
	if err != nil {
		t.Fatal(err)
	}
	if versions, err := store.Versions(f.ctx, room.ID); err != nil || len(versions) != 0 {
		t.Fatalf("a fresh room's history = %#v, %v", versions, err)
	}
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	add := func(roomID, id string, at time.Time, state string) {
		t.Helper()
		version := history.Version{ID: id, At: at, By: f.crew.Username, Checksum: collabSum([]byte(state))}
		if err := store.AddVersion(f.ctx, roomID, version, []byte(state)); err != nil {
			t.Fatalf("AddVersion(%s) error = %v", id, err)
		}
	}
	add(room.ID, "v-late", base.Add(2*time.Minute), "third")
	add(room.ID, "v-early", base, "first")
	add(room.ID, "v-mid", base.Add(time.Minute), "second")
	add(other.ID, "v-other", base, "elsewhere")

	versions, err := store.Versions(f.ctx, room.ID)
	if err != nil || len(versions) != 3 {
		t.Fatalf("Versions() = %#v, %v", versions, err)
	}
	if versions[0].ID != "v-early" || versions[1].ID != "v-mid" || versions[2].ID != "v-late" {
		t.Fatalf("versions out of order: %#v", versions)
	}
	if versions[0].Size != len("first") || versions[0].By != f.crew.Username || !versions[0].At.Equal(base) {
		t.Fatalf("version details = %#v", versions[0])
	}

	version, state, err := store.ReadVersion(f.ctx, room.ID, "v-mid")
	if err != nil || string(state) != "second" || version.ID != "v-mid" {
		t.Fatalf("ReadVersion() = %#v, %q, %v", version, state, err)
	}
	if _, _, err := store.ReadVersion(f.ctx, room.ID, "v-other"); !errors.Is(err, history.ErrNoVersion) {
		t.Fatalf("a version read through another room: %v", err)
	}
	damaged := history.Version{ID: "v-damaged", At: base.Add(3 * time.Minute), Checksum: collabSum([]byte("intended"))}
	if err := store.AddVersion(f.ctx, room.ID, damaged, []byte("actual")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ReadVersion(f.ctx, room.ID, "v-damaged"); !errors.Is(err, history.ErrNoVersion) {
		t.Fatalf("a version whose bytes don't match its checksum read back: %v", err)
	}

	if err := store.DeleteVersions(f.ctx, room.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteVersions(f.ctx, room.ID, []string{"v-early", "v-damaged", "v-other"}); err != nil {
		t.Fatal(err)
	}
	if left, _ := store.Versions(f.ctx, room.ID); len(left) != 2 || left[0].ID != "v-mid" {
		t.Fatalf("versions after deleting = %#v", left)
	}
	if kept, _ := store.Versions(f.ctx, other.ID); len(kept) != 1 {
		t.Fatalf("deleting one room's versions touched another's: %#v", kept)
	}
}

func TestCollabHistoryDaysFollowTheSpacesLevel(t *testing.T) {
	f := newRolesFixture(t, "collab-days")
	store := f.database.CollabStore()
	defer store.Close()
	t.Setenv("MISTY_SPACE_LEVELS", "unlimited")
	if days, err := store.HistoryDays(f.ctx, f.space.ID); err != nil || days != 0 {
		t.Fatalf("history days without levels = %d, %v, want unlimited", days, err)
	}
	t.Setenv("MISTY_SPACE_LEVELS", `{"thresholds":[2],"levels":[{"history_days":7},{"history_days":30}]}`)
	if days, err := store.HistoryDays(f.ctx, f.space.ID); err != nil || days != 7 {
		t.Fatalf("history days at the base level = %d, %v", days, err)
	}
	if err := f.database.SetSpaceBoosts(f.ctx, f.space.ID, f.crew.ID, 2); err != nil {
		t.Fatal(err)
	}
	if days, err := store.HistoryDays(f.ctx, f.space.ID); err != nil || days != 30 {
		t.Fatalf("history days once boosted = %d, %v", days, err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	if days, err := store.HistoryDays(f.ctx, f.space.ID); err != nil || days != 7 {
		t.Fatalf("a removed member's boosts still count: %d, %v", days, err)
	}
}
