package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/lib/pq"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func controlSignals(t *testing.T, dsn string) func(settle time.Duration) []string {
	t.Helper()
	listener := pq.NewListener(dsn, time.Second, time.Minute, nil)
	t.Cleanup(func() { _ = listener.Close() })
	if err := listener.Listen("misty_space_control"); err != nil {
		t.Fatal(err)
	}
	return func(settle time.Duration) []string {
		kinds := []string{}
		for {
			select {
			case notification := <-listener.Notify:
				if notification == nil {
					continue
				}
				var payload map[string]string
				if json.Unmarshal([]byte(notification.Extra), &payload) == nil && payload["integration_id"] != "" {
					kinds = append(kinds, payload["kind"])
				}
			case <-time.After(settle):
				return kinds
			}
		}
	}
}

func TestIntegrationChangesSignalRoomsOnlyWhenItsRightsChange(t *testing.T) {
	f := newRolesFixture(t, "integration-signals")
	_, hash := newIntegrationToken(t)
	created, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID,
		SpaceIntegrationInput{Name: "Board bot", Access: []string{"rooms.read"}, KeyPrefix: "app:board:"}, hash)
	if err != nil {
		t.Fatal(err)
	}
	signals := controlSignals(t, f.database.DSN)
	avatar := json.RawMessage(`{"emoji":"🛠️"}`)
	if _, err := f.database.UpdateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID, created.ID, SpaceIntegrationPatch{Avatar: avatar}); err != nil {
		t.Fatal(err)
	}
	if got := signals(300 * time.Millisecond); len(got) != 0 {
		t.Fatalf("a new picture signalled %v, want nothing", got)
	}
	if _, err := f.database.UpdateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID, created.ID,
		SpaceIntegrationPatch{Access: []string{"rooms.read", "rooms.write"}, SetAccess: true}); err != nil {
		t.Fatal(err)
	}
	if got := signals(time.Second); len(got) != 1 || got[0] != CollabSignalIntegrationChanged {
		t.Fatalf("widening access signalled %v, want one change", got)
	}
	_, replacement := newIntegrationToken(t)
	if err := f.database.ReplaceSpaceIntegrationToken(f.ctx, f.owner.ID, f.space.ID, created.ID, replacement); err != nil {
		t.Fatal(err)
	}
	if got := signals(time.Second); len(got) != 1 || got[0] != CollabSignalIntegrationEnded {
		t.Fatalf("a new token signalled %v, want the old one's rooms ended", got)
	}
}

func TestIntegrationEditsNeedTheirManagerAndAnIntegrationThatExists(t *testing.T) {
	f := newRolesFixture(t, "integration-edits")
	_, hash := newIntegrationToken(t)
	if _, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID,
		SpaceIntegrationInput{Name: "  ", Access: []string{"rooms.read"}}, hash); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a blank name error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID,
		SpaceIntegrationInput{Name: "Bot", Access: []string{"rooms.read"}, KeyPrefix: "app:\nboard:"}, hash); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a key prefix with a control character error = %v, want ErrSpaceInvalid", err)
	}
	created, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID, SpaceIntegrationInput{Name: "Bot", Access: []string{"rooms.read"}}, hash)
	if err != nil {
		t.Fatal(err)
	}
	_, replacement := newIntegrationToken(t)
	if err := f.database.ReplaceSpaceIntegrationToken(f.ctx, f.rest.ID, f.space.ID, created.ID, replacement); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member replaced the token: %v", err)
	}
	if err := f.database.RemoveSpaceIntegration(f.ctx, f.rest.ID, f.space.ID, created.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member removed the integration: %v", err)
	}
	if err := f.database.ReplaceSpaceIntegrationToken(f.ctx, f.owner.ID, f.space.ID, "integration_missing", replacement); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("replacing a missing integration's token error = %v, want ErrSpaceNotFound", err)
	}
	name := "Renamed"
	if _, err := f.database.UpdateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID, "integration_missing", SpaceIntegrationPatch{Name: &name}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("updating a missing integration error = %v, want ErrSpaceNotFound", err)
	}
	blank := ""
	if _, err := f.database.UpdateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID, created.ID, SpaceIntegrationPatch{Name: &blank}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("blanking the name error = %v, want ErrSpaceInvalid", err)
	}
	if found, err := f.database.SpaceIntegrationByToken(f.ctx, hash); err != nil || found.Name != "Bot" {
		t.Fatalf("a refused edit changed the integration: %#v, %v", found, err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, f.space.ID, f.space.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpaceIntegrationByToken(f.ctx, hash); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a deleted Space's integration still exchanges its token: %v", err)
	}
	if err := f.database.RequireSpacePermission(f.ctx, f.owner.ID, f.space.ID, spaces.PermissionIntegrationsManage); err == nil {
		t.Fatal("the owner of a deleted Space still manages it")
	}
}
