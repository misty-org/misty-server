package db_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

type chatFixture struct {
	pushFixture
	space, ana, ben string
	targets         map[string]string
}

// newChatFixture puts the phones' owner, Ana and Ben in one Space.
func newChatFixture(t *testing.T) chatFixture {
	t.Helper()
	f := chatFixture{pushFixture: newPushFixture(t), targets: map[string]string{}}
	f.register(t)
	ctx := context.Background()
	made, err := f.database.CreateSpace(ctx, f.user, "Harbor", "")
	if err != nil {
		t.Fatal(err)
	}
	f.space = made.Space.ID
	for name, id := range map[string]*string{"ana": &f.ana, "ben": &f.ben} {
		user, err := f.database.CreateUserWithUsername(name, name+"@example.com", "password123")
		if err != nil {
			t.Fatal(err)
		}
		*id = user.ID
		f.exec(t, `INSERT INTO space_members(space_id,user_id,role) VALUES($1,$2,'member')`, f.space, user.ID)
	}
	for _, session := range []string{f.iphone, f.android} {
		var id string
		f.scan(t, `SELECT id FROM session_push_targets WHERE session_hash=$1`, &id, session)
		f.targets[session] = id
	}
	return f
}

func (f chatFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if err := f.database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f chatFixture) scan(t *testing.T, query string, into any, args ...any) {
	t.Helper()
	if err := f.database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(query, args...).Scan(into)
	}); err != nil {
		t.Fatal(err)
	}
}

func (f chatFixture) chat(t *testing.T) push.Notice {
	t.Helper()
	made, err := push.New(push.Chat, push.Fields{Space: f.space, Channel: "everyone"})
	if err != nil {
		t.Fatal(err)
	}
	return made
}

// says writes a message in the Space's first channel and queues what it would tell people.
func (f chatFixture) says(t *testing.T, sender string, content ...db.MessageSpan) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(ctx, sender, f.space, content, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.database.QueueChatPush(ctx, db.ChatPush{SpaceID: f.space, SenderID: sender, Content: content}, f.chat(t)); err != nil {
		t.Fatal(err)
	}
}

func (f chatFixture) filter(t *testing.T, session string, filter db.PushFilter) {
	t.Helper()
	if err := f.database.SetPushFilter(context.Background(), f.user, session, filter); err != nil {
		t.Fatal(err)
	}
}

func (f chatFixture) waiting(t *testing.T, session string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM push_outbox WHERE target_id=$1`, f.targets[session])
}

func (f chatFixture) digest(t *testing.T, session string) db.ChatPushDigest {
	t.Helper()
	digest, err := f.database.ChatPushDigest(context.Background(), f.targets[session], f.chat(t).PushCollapse(), f.space, "")
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func text(words string) db.MessageSpan { return db.MessageSpan{Type: "text", Text: words} }

func TestAChannelTellsOnlyWhoAskedAndJoinsOneNotice(t *testing.T) {
	f := newChatFixture(t)
	f.filter(t, f.iphone, db.PushFilter{Spaces: "all"})
	f.says(t, f.ana, text("Morning"))
	f.says(t, f.ben, text("Hello"))
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 1 || android != 0 {
		t.Fatalf("%d notices wait for the phone that wants everything, %d for the other", ios, android)
	}
	mention := db.MessageSpan{Type: "mention", UserID: f.user, Label: "@phone_owner"}
	var before, after bool
	soon := `SELECT send_after<now()+interval '20 seconds' FROM push_outbox WHERE target_id=$1`
	f.scan(t, soon, &before, f.targets[f.iphone])
	f.says(t, f.ana, mention)
	f.scan(t, soon, &after, f.targets[f.iphone])
	if before || !after {
		t.Fatalf("soon before the mention: %v, after it: %v", before, after)
	}
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 1 || android != 1 {
		t.Fatalf("%d and %d notices after a mention", ios, android)
	}
	if got := f.digest(t, f.iphone); got.Messages != 3 || got.Mentions != 1 || !slices.Equal(got.From, []string{"ana", "ben"}) ||
		got.Space != "Harbor" || got.Audience != db.ChannelAudienceSpace || got.Quiet {
		t.Fatalf("all of the channel: %+v", got)
	}
	if got := f.digest(t, f.android); got.Messages != 1 || got.Mentions != 1 {
		t.Fatalf("mentions only: %+v", got)
	}
	f.says(t, f.user, text("My own words"))
	if got := f.digest(t, f.iphone); got.Messages != 3 {
		t.Fatalf("the owner's own message was counted: %+v", got)
	}
}

func TestMutedAndTurnedOffPhonesHearNothing(t *testing.T) {
	f := newChatFixture(t)
	f.filter(t, f.iphone, db.PushFilter{Spaces: "all", Muted: []string{f.space + "/everyone"}})
	f.filter(t, f.android, db.PushFilter{Spaces: "off"})
	f.says(t, f.ana, db.MessageSpan{Type: "mention", UserID: f.user, Label: "@phone_owner"})
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios+android != 0 {
		t.Fatalf("%d and %d notices wait", ios, android)
	}
}

func TestReadingAChatTakesItsNoticeOffTheOtherPhone(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	f.says(t, f.ana, db.MessageSpan{Type: "mention", UserID: f.user, Label: "@phone_owner"})
	f.exec(t, `DELETE FROM push_outbox`)
	collapse := f.chat(t).PushCollapse()
	for _, target := range f.targets {
		if err := f.database.PushShown(ctx, target, collapse); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.digest(t, f.iphone); !got.Quiet {
		t.Fatal("a second notice right after the first makes a sound")
	}
	if badge, err := f.database.PushBadge(ctx, f.targets[f.iphone], "agents"); err != nil || badge != 2 {
		t.Fatalf("badge %d: %v", badge, err)
	}
	f.exec(t, `UPDATE space_members SET read_message_seq=(SELECT max(seq) FROM space_messages) WHERE user_id=$1`, f.user)
	read, err := push.New(push.Read, push.Fields{Space: f.space, Channel: "everyone"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.ClearChatPush(ctx, f.user, f.iphone, collapse, read); err != nil {
		t.Fatal(err)
	}
	if got := f.digest(t, f.iphone); got.Messages != 0 {
		t.Fatalf("read messages are still told: %+v", got)
	}
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 0 || android != 1 {
		t.Fatalf("%d and %d wait after reading on the iPhone", ios, android)
	}
	if n := f.count(t, `SELECT count(*) FROM push_shown`); n != 0 {
		t.Fatalf("%d notices still count as shown", n)
	}
}

func TestAgentsShareOneNoticeUntilTheOwnerLooks(t *testing.T) {
	f := newChatFixture(t)
	ctx := context.Background()
	turn := func(session, state string) {
		if _, err := f.database.UpsertOwnerAgentSession(ctx, f.user, db.PutOwnerAgentSessionInput{
			ID: session, WorkspaceID: "w1", DeviceID: "dev_1", EngineID: "claude", Title: "Secret plan"}); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `INSERT INTO owner_agent_turns(owner_user_id,session_id,id,state,document,byte_size,started_at,state_at)
			VALUES($1,$2,$2||'-1',$3,'{}',2,now(),now())`, f.user, session, state)
	}
	digest := func(session string) db.AgentsPushDigest {
		got, err := f.database.AgentsPushDigest(ctx, f.targets[session])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	f.filter(t, f.android, db.PushFilter{Spaces: "mentions", Agents: "needs_you"})
	agents, err := push.New(push.Agents, push.Fields{})
	if err != nil {
		t.Fatal(err)
	}
	turn("s1", "completed")
	if err := f.database.QueueAgentsPushWithSeverity(ctx, f.user, "", db.NotificationSeverityDone, agents); err != nil {
		t.Fatal(err)
	}
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 1 || android != 0 {
		t.Fatalf("%d and %d wait after one finished", ios, android)
	}
	if got := digest(f.iphone); got.Finished != 1 || got.NeedsYou != 0 || got.Conversation != "s1" {
		t.Fatalf("one finished: %+v", got)
	}
	turn("s2", "needs_you")
	if err := f.database.QueueAgentsPushWithSeverity(ctx, f.user, "", db.NotificationSeverityNeedsAction, agents); err != nil {
		t.Fatal(err)
	}
	if ios, android := f.waiting(t, f.iphone), f.waiting(t, f.android); ios != 1 || android != 1 {
		t.Fatalf("%d and %d wait after one asked", ios, android)
	}
	if got := digest(f.iphone); got.Finished != 1 || got.NeedsYou != 1 || got.Conversation != "" {
		t.Fatalf("one finished, one asks: %+v", got)
	}
	if got := digest(f.android); got.Finished != 0 || got.NeedsYou != 1 || got.Conversation != "s2" {
		t.Fatalf("only what needs the owner: %+v", got)
	}
	if err := f.database.SeePush(ctx, f.user, f.iphone); err != nil {
		t.Fatal(err)
	}
	if got := digest(f.iphone); got.NeedsYou+got.Finished != 0 {
		t.Fatalf("what the owner saw is still news: %+v", got)
	}
}
