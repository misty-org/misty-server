package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func unreadIn(t *testing.T, f channelsFixture, user *User, conversationID string) int64 {
	t.Helper()
	conversations, _, err := f.database.SpaceConversationsWithUnread(f.ctx, user.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range conversations {
		if conversation.ID == conversationID {
			return conversation.UnreadCount
		}
	}
	t.Fatalf("conversation %s not listed for %s", conversationID, user.Email)
	return 0
}

func TestChannelReadMarkersOnlyMoveForward(t *testing.T) {
	f := newChannelsFixture(t, "channel-reads")
	channel := f.channel(t, "Reads")
	first := f.say(t, f.crew, channel.ID, "one")
	f.say(t, f.crew, channel.ID, "two")
	f.say(t, f.crew, channel.ID, "three")
	if unread := unreadIn(t, f, f.rest, channel.ID); unread != 3 {
		t.Fatalf("unread = %d, want 3", unread)
	}
	if unread := unreadIn(t, f, f.crew, channel.ID); unread != 0 {
		t.Fatalf("the author has %d unread of their own", unread)
	}
	if err := f.database.MarkSpaceConversationRead(f.ctx, f.rest.ID, f.space.ID, channel.ID, first.Seq); err != nil {
		t.Fatal(err)
	}
	if unread := unreadIn(t, f, f.rest, channel.ID); unread != 2 {
		t.Fatalf("unread after the first = %d, want 2", unread)
	}
	if err := f.database.MarkSpaceConversationRead(f.ctx, f.rest.ID, f.space.ID, channel.ID, 1<<40); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MarkSpaceConversationRead(f.ctx, f.rest.ID, f.space.ID, channel.ID, first.Seq); err != nil {
		t.Fatal(err)
	}
	if unread := unreadIn(t, f, f.rest, channel.ID); unread != 0 {
		t.Fatalf("unread after reading all then going back = %d, want 0", unread)
	}
	if err := f.database.MarkSpaceConversationRead(f.ctx, f.rest.ID, f.space.ID, channel.ID, -1); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a negative marker: %v", err)
	}
	if err := f.database.MarkSpaceConversationRead(f.ctx, f.stranger.ID, f.space.ID, channel.ID, 0); err == nil {
		t.Fatal("a stranger marked the channel read")
	}
	if err := f.database.MarkSpaceConversationRead(f.ctx, f.rest.ID, f.space.ID, "", 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("marking no conversation: %v", err)
	}
	markers := 0
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.rest.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.EventType == "read.updated" {
			markers++
		}
	}
	if markers != 2 {
		t.Fatalf("read markers told to the reader = %d, want one per forward move", markers)
	}
	crewEvents, _, err := f.database.SpaceEventsAfter(f.ctx, f.crew.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range crewEvents {
		if event.EventType == "read.updated" {
			t.Fatal("someone else's read marker reached the crew")
		}
	}
}

func TestRealtimeTicketsAreSingleUseAndExpire(t *testing.T) {
	f := newChannelsFixture(t, "realtime-tickets")
	live := RealtimeTicket{UserID: f.rest.ID, SessionID: "session-a", JKT: "key-a", After: 42}
	if err := f.database.CreateRealtimeTicket(f.ctx, live, "ticket-live", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	old := RealtimeTicket{UserID: f.rest.ID, SessionID: "session-a", JKT: "key-a"}
	if err := f.database.CreateRealtimeTicket(f.ctx, old, "ticket-old", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	ticket, err := f.database.ConsumeRealtimeTicket(f.ctx, "ticket-live")
	if err != nil || ticket != live {
		t.Fatalf("ConsumeRealtimeTicket = %#v %v", ticket, err)
	}
	for _, ticket := range []string{"ticket-live", "ticket-old", "ticket-unknown"} {
		if _, err := f.database.ConsumeRealtimeTicket(f.ctx, ticket); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("ticket %s redeemed: %v", ticket, err)
		}
	}
}

func TestOwnershipPassesOnlyFromTheOwnerToAMember(t *testing.T) {
	f := newChannelsFixture(t, "ownership")
	if err := f.database.TransferSpaceOwnership(f.ctx, f.crew.ID, f.space.ID, f.rest.ID); err == nil {
		t.Fatal("a member gave the Space away")
	}
	if err := f.database.TransferSpaceOwnership(f.ctx, f.owner.ID, f.space.ID, f.stranger.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("the Space went to a stranger: %v", err)
	}
	own := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Own")
	if err := f.database.TransferSpaceOwnership(f.ctx, f.owner.ID, own.ID, f.crew.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a Space went to someone who isn't in it: %v", err)
	}
	if err := f.database.TransferSpaceOwnership(f.ctx, f.owner.ID, f.space.ID, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	space, err := f.database.SpaceByID(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || space.OwnerUserID != f.crew.ID {
		t.Fatalf("owner after transfer = %#v, %v", space, err)
	}
	if err := f.database.TransferSpaceOwnership(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err == nil {
		t.Fatal("the former owner still gave the Space away")
	}
	if err := f.database.TransferSpaceOwnership(f.ctx, f.crew.ID, f.space.ID, f.owner.ID); err != nil {
		t.Fatalf("the new owner handed it back: %v", err)
	}
	if events := f.eventsFor(t, f.rest, f.crew.ID); !contains(events, "owner.transferred") {
		t.Fatalf("members were not told who owns the Space: %v", events)
	}
}

func searchKinds(hits []SpaceSearchHit) map[string]string {
	out := map[string]string{}
	for _, hit := range hits {
		out[hit.ID] = hit.Kind + ":" + hit.Text
	}
	return out
}

func TestSearchAcrossSpacesFindsOnlyWhatTheReaderMaySee(t *testing.T) {
	f := newChannelsFixture(t, "search-kinds")
	everyone := SpaceResourceAudience{Kind: SpaceAudienceSpace}
	shared, err := f.database.CreateSpaceNoteWithVisibility(f.ctx, f.crew.ID, f.space.ID, "Zeppelin route", everyone, "Over the hills", "public")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := f.database.CreateSpaceNoteWithVisibility(f.ctx, f.crew.ID, f.space.ID, "Zeppelin budget", everyone, "Numbers", "private")
	if err != nil {
		t.Fatal(err)
	}
	channel := f.channel(t, "Hangar")
	spoken, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, channel.ID,
		[]MessageSpan{{Type: "text", Text: "zeppelin lands at noon, "}, {Type: "mention", UserID: f.rest.ID, Label: "rest"}}, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	private := f.privateChannel(t)
	hidden := f.say(t, f.crew, private.ID, "zeppelin crew only")
	elsewhere := createTestSpace(t, f.database, f.ctx, f.stranger.ID, "Other")
	if _, err := f.database.CreateSpaceNote(f.ctx, f.stranger.ID, elsewhere.ID, "Zeppelin elsewhere"); err != nil {
		t.Fatal(err)
	}

	hits, err := f.database.SearchSpaces(f.ctx, f.rest.ID, "zeppelin", "", true, true, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := searchKinds(hits)
	if len(found) != 2 || found[shared.ID] != "note:Over the hills" || found[spoken.ID] != "message:zeppelin lands at noon, rest" {
		t.Fatalf("rest found %v", found)
	}
	if _, ok := found[secret.ID]; ok {
		t.Fatal("someone else's private note was found")
	}
	crewHits, err := f.database.SearchSpaces(f.ctx, f.crew.ID, "zeppelin", f.space.ID, false, true, 20)
	if err != nil {
		t.Fatal(err)
	}
	crewFound := searchKinds(crewHits)
	if len(crewFound) != 2 || crewFound[hidden.ID] == "" || crewFound[spoken.ID] == "" {
		t.Fatalf("crew's message search = %v", crewFound)
	}
	if hits, err := f.database.SearchSpaces(f.ctx, f.rest.ID, " !! ", "", true, true, 20); err != nil || len(hits) != 0 {
		t.Fatalf("a query of no words = %#v, %v", hits, err)
	}
	if _, err := f.database.SearchSpaces(f.ctx, f.stranger.ID, "zeppelin", f.space.ID, true, true, 20); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger searched the Space: %v", err)
	}
	if _, err := f.database.SearchSpaceNotes(f.ctx, f.stranger.ID, f.space.ID, "zeppelin", 20); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger searched the Space's notes: %v", err)
	}
	if notes, err := f.database.SearchSpaceNotes(f.ctx, f.crew.ID, f.space.ID, "zeppelin", 20); err != nil || len(notes) != 2 || !notes[0].CanDelete {
		t.Fatalf("the author's own note search = %#v, %v", notes, err)
	}
	if messages, err := f.database.SearchSpaceMessages(f.ctx, f.rest.ID, f.space.ID, "zeppelin", 20); err != nil || len(messages) != 1 || messages[0].ID != spoken.ID {
		t.Fatalf("rest's message search = %#v, %v", messages, err)
	}
}
