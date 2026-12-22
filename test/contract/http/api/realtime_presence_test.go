package api

import (
	"encoding/json"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"

	"github.com/misty-org/misty-server/test/testkit"
)

func openPresenceTestDatabase(t *testing.T) *db.Database {
	t.Helper()
	return testkit.OpenDatabase(t)
}

func uniqueTestEmail(label string) string {
	return fmt.Sprintf("presence-%s-%d@example.com", label, time.Now().UnixNano())
}

func newTestRealtimeClient(userID string) *RealtimeClient {
	return &RealtimeClient{UserID: userID, Send: make(chan []byte, 10), Done: make(chan struct{})}
}

type presenceMessage struct {
	Type    string           `json:"type"`
	SpaceID string           `json:"space_id"`
	Viewers []PresenceViewer `json:"viewers"`
}

func viewerStatus(viewers []PresenceViewer, userID string) (active bool, found bool) {
	for _, viewer := range viewers {
		if viewer.UserID == userID {
			return viewer.Active, true
		}
	}
	return false, false
}

func readPresenceMessage(t *testing.T, client *RealtimeClient) presenceMessage {
	t.Helper()
	select {
	case payload := <-client.Send:
		var msg presenceMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			t.Fatalf("unmarshal presence message: %v", err)
		}
		return msg
	default:
		t.Fatal("expected a presence message, got none")
		return presenceMessage{}
	}
}

func assertNoMessage(t *testing.T, client *RealtimeClient, context string) {
	t.Helper()
	select {
	case payload := <-client.Send:
		t.Fatalf("%s: expected no message, got %s", context, payload)
	default:
	}
}

func TestRealtimePresenceRejectsNonMembers(t *testing.T) {
	database := openPresenceTestDatabase(t)
	ctx := context.Background()

	owner, err := database.CreateUser(uniqueTestEmail("owner"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(owner) error = %v", err)
	}
	outsider, err := database.CreateUser(uniqueTestEmail("outsider"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(outsider) error = %v", err)
	}
	space, err := database.TestingCreateSpace(ctx, owner.ID, "Presence")
	if err != nil {
		t.Fatalf("CreateSpace(owner) error = %v", err)
	}

	service := NewRealtimeService(database, "")
	ownerClient := newTestRealtimeClient(owner.ID)
	outsiderClient := newTestRealtimeClient(outsider.ID)

	service.SetViewingPlace(ownerClient, space.ID, true, "", "")
	msg := readPresenceMessage(t, ownerClient)
	if msg.Type != "presence" || msg.SpaceID != space.ID || len(msg.Viewers) != 1 || msg.Viewers[0].UserID != owner.ID || !msg.Viewers[0].Active {
		t.Fatalf("owner presence message = %#v, want solo active owner", msg)
	}

	service.SetViewingPlace(outsiderClient, space.ID, true, "", "")
	assertNoMessage(t, ownerClient, "owner after outsider's rejected viewing claim")
	assertNoMessage(t, outsiderClient, "outsider after rejected viewing claim")

	service.Mu.RLock()
	_, outsiderTrackedAsViewer := service.Viewers[space.ID][outsiderClient]
	service.Mu.RUnlock()
	if outsiderTrackedAsViewer {
		t.Fatal("outsider must not be tracked as a viewer of a Space it does not belong to")
	}

	member, err := database.CreateUser(uniqueTestEmail("member"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(member) error = %v", err)
	}
	invite, err := database.TestingInviteToSpace(ctx, owner.ID, space.ID, member.Email)
	if err != nil {
		t.Fatalf("InviteToSpace() error = %v", err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, member.ID, invite.ID, true); err != nil {
		t.Fatalf("RespondToSpaceInvite() error = %v", err)
	}
	memberClient := newTestRealtimeClient(member.ID)
	service.SetViewingPlace(memberClient, space.ID, true, "", "")

	ownerMsg := readPresenceMessage(t, ownerClient)
	ownerActive, ownerFound := viewerStatus(ownerMsg.Viewers, owner.ID)
	memberActive, memberFound := viewerStatus(ownerMsg.Viewers, member.ID)
	if len(ownerMsg.Viewers) != 2 || !ownerFound || !ownerActive || !memberFound || !memberActive {
		t.Fatalf("owner presence after member joined = %#v, want owner and member both active", ownerMsg)
	}
	memberMsg := readPresenceMessage(t, memberClient)
	if len(memberMsg.Viewers) != 2 {
		t.Fatalf("member presence on join = %#v, want owner and member", memberMsg)
	}

	service.SetViewingPlace(memberClient, space.ID, false, "", "")
	ownerMsgAfterIdle := readPresenceMessage(t, ownerClient)
	memberActiveAfterIdle, memberFoundAfterIdle := viewerStatus(ownerMsgAfterIdle.Viewers, member.ID)
	if len(ownerMsgAfterIdle.Viewers) != 2 || !memberFoundAfterIdle || memberActiveAfterIdle {
		t.Fatalf("owner presence after member went idle = %#v, want member present but idle", ownerMsgAfterIdle)
	}

	service.SetViewingPlace(memberClient, "", false, "", "")
	ownerMsgAfterLeave := readPresenceMessage(t, ownerClient)
	if len(ownerMsgAfterLeave.Viewers) != 1 || ownerMsgAfterLeave.Viewers[0].UserID != owner.ID {
		t.Fatalf("owner presence after member left = %#v, want solo owner", ownerMsgAfterLeave)
	}

	secondMemberClient := newTestRealtimeClient(member.ID)
	service.SetViewingPlace(secondMemberClient, space.ID, true, "", "")
	readPresenceMessage(t, ownerClient)
	readPresenceMessage(t, secondMemberClient)

	service.Unregister(secondMemberClient)
	ownerMsgAfterDisconnect := readPresenceMessage(t, ownerClient)
	if len(ownerMsgAfterDisconnect.Viewers) != 1 || ownerMsgAfterDisconnect.Viewers[0].UserID != owner.ID {
		t.Fatalf("owner presence after disconnect = %#v, want solo owner", ownerMsgAfterDisconnect)
	}

	service.Mu.RLock()
	_, spaceStillTracked := service.Viewers[space.ID][secondMemberClient]
	service.Mu.RUnlock()
	if spaceStillTracked {
		t.Fatal("disconnected client must be removed from the viewers map")
	}
}

func TestRealtimePresenceCarriesOnlyKnownPlaces(t *testing.T) {
	database := openPresenceTestDatabase(t)
	ctx := context.Background()

	owner, err := database.CreateUser(uniqueTestEmail("place-owner"), "password123")
	if err != nil {
		t.Fatalf("CreateUser(owner) error = %v", err)
	}
	space, err := database.TestingCreateSpace(ctx, owner.ID, "Places")
	if err != nil {
		t.Fatalf("CreateSpace(owner) error = %v", err)
	}
	service := NewRealtimeService(database, "")
	client := newTestRealtimeClient(owner.ID)

	service.SetViewingPlace(client, space.ID, true, "app", "deckcraft")
	msg := readPresenceMessage(t, client)
	if len(msg.Viewers) != 1 || msg.Viewers[0].Place != "app" || msg.Viewers[0].ItemID != "deckcraft" {
		t.Fatalf("presence in an app = %#v, want place app and its id", msg)
	}

	service.SetViewingPlace(client, space.ID, true, "lab", "note_0123-abc")
	msg = readPresenceMessage(t, client)
	if msg.Viewers[0].Place != "" || msg.Viewers[0].ItemID != "" {
		t.Fatalf("presence in a dropped place = %#v, want no place", msg)
	}

	service.SetViewingPlace(client, space.ID, true, "app", "deckcraft")
	readPresenceMessage(t, client)

	service.SetViewingPlace(client, space.ID, true, "my secret plans", "")
	msg = readPresenceMessage(t, client)
	if msg.Viewers[0].Place != "" || msg.Viewers[0].ItemID != "" {
		t.Fatalf("presence with an unknown place = %#v, want no place", msg)
	}

	service.SetViewingPlace(client, space.ID, true, "app", "not an id / ../x")
	msg = readPresenceMessage(t, client)
	if msg.Viewers[0].Place != "app" || msg.Viewers[0].ItemID != "" {
		t.Fatalf("presence with a malformed item = %#v, want place app and no item", msg)
	}
}
