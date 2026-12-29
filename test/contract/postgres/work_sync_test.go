package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

type syncedWorkspace struct {
	ID        string `json:"id"`
	SpaceID   string `json:"spaceId"`
	Archived  bool   `json:"archived"`
	LeftSpace string `json:"leftSpace"`
	Sleeping  *bool  `json:"sleeping"`
}

func (f rolesFixture) putWorkspaces(t *testing.T, of *User, list string) *WorkSyncSnapshot {
	t.Helper()
	before, err := f.database.GetWorkSync(f.ctx, of.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := f.database.PutWorkSync(f.ctx, of.ID, PutWorkSyncInput{ExpectedRevision: before.Revision, Workspaces: json.RawMessage(list)})
	if err != nil {
		t.Fatalf("PutWorkSync() = %v", err)
	}
	return saved
}

func (f rolesFixture) workspaces(t *testing.T, of *User) (int64, []syncedWorkspace) {
	t.Helper()
	snapshot, err := f.database.GetWorkSync(f.ctx, of.ID)
	if err != nil {
		t.Fatal(err)
	}
	items := []syncedWorkspace{}
	if err := json.Unmarshal(snapshot.Workspaces, &items); err != nil {
		t.Fatal(err)
	}
	return snapshot.Revision, items
}

func TestALongListOfWorkspacesIsKept(t *testing.T) {
	f := newRolesFixture(t, "work-long")
	items := make([]string, 120)
	for at := range items {
		items[at] = fmt.Sprintf(`{"id":"w%d","spaceId":%q,"name":%q}`, at, f.space.ID, strings.Repeat("n", 100))
	}
	list := "[" + strings.Join(items, ",") + "]"
	if len(list) <= 8<<10 {
		t.Fatalf("the list is only %d bytes", len(list))
	}
	saved := f.putWorkspaces(t, f.crew, list)
	if _, kept := f.workspaces(t, f.crew); len(kept) != len(items) || kept[119].ID != "w119" {
		t.Fatalf("%d of %d workspaces came back", len(kept), len(items))
	}
	if _, err := f.database.PutWorkSync(f.ctx, f.crew.ID, PutWorkSyncInput{ExpectedRevision: saved.Revision - 1, Workspaces: json.RawMessage("[]")}); !errors.Is(err, ErrWorkSyncConflict) {
		t.Fatalf("an old list won: %v", err)
	}
}

func TestLeavingASpacePutsItsWorkspacesAway(t *testing.T) {
	for name, leave := range map[string]func(*testing.T, rolesFixture) error{
		"leaving": func(_ *testing.T, f rolesFixture) error { return f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID) },
		"removal": func(_ *testing.T, f rolesFixture) error {
			return f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
		},
		"deletion": func(_ *testing.T, f rolesFixture) error {
			return f.database.DeleteSpace(f.ctx, f.owner.ID, f.space.ID, f.space.Name)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRolesFixture(t, "work-"+name)
			other := f.secondSpace(t, "Elsewhere")
			list := fmt.Sprintf(`[{"id":"w1","spaceId":%q,"sleeping":true},{"id":"w2","spaceId":%q},{"id":"w3","spaceId":%q,"archived":true}]`, f.space.ID, other.ID, f.space.ID)
			before := f.putWorkspaces(t, f.crew, list)
			f.putWorkspaces(t, f.rest, list)
			if err := leave(t, f); err != nil {
				t.Fatal(err)
			}
			revision, items := f.workspaces(t, f.crew)
			if revision != before.Revision+1 || len(items) != 3 {
				t.Fatalf("after %s: revision %d, %+v", name, revision, items)
			}
			for at, id := range []string{"w1", "w2", "w3"} {
				item, gone := items[at], id != "w2"
				if item.ID != id || item.Archived != gone || (item.LeftSpace == f.space.Name) != gone || item.Sleeping != nil {
					t.Errorf("after %s %s = %+v", name, id, item)
				}
			}
			_, theirs := f.workspaces(t, f.rest)
			if theirs[0].Archived != (name == "deletion") {
				t.Errorf("after %s someone else's workspace = %+v", name, theirs[0])
			}
		})
	}
}
