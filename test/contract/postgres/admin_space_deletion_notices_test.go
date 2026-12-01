package db

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

type adminControlNotice struct {
	Type    string   `json:"type"`
	SpaceID string   `json:"space_id"`
	UserIDs []string `json:"user_ids"`
}

func adminBulkMembers(t *testing.T, database *Database, spaceID, likeUserID string, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for index := range ids {
		ids[index] = uuid.NewString()
		name := fmt.Sprintf("admin_bulk_%d", index)
		exec(t, database, `INSERT INTO users(id,email,password_hash,license_id,username)
			SELECT $1,$2,password_hash,license_id,$3 FROM users WHERE id=$4`, ids[index], name+"@example.com", name, likeUserID)
		exec(t, database, `INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, spaceID, ids[index])
	}
	return ids
}

func TestAdminDeletingABigSpaceTellsEveryMemberInNoticesThatFit(t *testing.T) {
	f := newRolesFixture(t, "admin-big-delete")
	bulk := adminBulkMembers(t, f.database, f.space.ID, f.rest.ID, 230)
	listener := pq.NewListener(f.database.DSN, time.Second, time.Minute, nil)
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.Listen("misty_space_control"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, f.space.ID, f.space.Name); err != nil {
		t.Fatalf("DeleteSpace() error = %v", err)
	}
	want := map[string]bool{f.owner.ID: true, f.crew.ID: true, f.rest.ID: true}
	for _, id := range bulk {
		want[id] = true
	}
	told := map[string]int{}
	notices := 0
	deadline := time.After(10 * time.Second)
	for len(told) < len(want) {
		select {
		case notification := <-listener.Notify:
			if notification == nil {
				continue
			}
			var notice adminControlNotice
			if json.Unmarshal([]byte(notification.Extra), &notice) != nil || notice.Type != "space.deleted" || notice.SpaceID != f.space.ID {
				continue
			}
			if len(notification.Extra) > 7000 && len(notice.UserIDs) > 1 {
				t.Fatalf("a notice of %d bytes carried %d people", len(notification.Extra), len(notice.UserIDs))
			}
			notices++
			for _, id := range notice.UserIDs {
				told[id]++
			}
		case <-deadline:
			t.Fatalf("told %d of %d members in %d notices", len(told), len(want), notices)
		}
	}
	if notices < 2 {
		t.Fatalf("%d members were told in %d notice, want it split", len(want), notices)
	}
	for id, times := range told {
		if !want[id] || times != 1 {
			t.Fatalf("user %s was told %d times (member %v)", id, times, want[id])
		}
	}
	if got := text(t, f.database, `SELECT lifecycle_state FROM spaces WHERE id=$1`, f.space.ID); got != "pending_deletion" {
		t.Fatalf("lifecycle_state = %q, want pending_deletion", got)
	}
}
