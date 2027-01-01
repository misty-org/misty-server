package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// bot makes a Bot that lives on the person's first computer, without the signed card these tests don't look at.
func (f rolesFixture) bot(t *testing.T, of *User, id string) {
	t.Helper()
	if _, err := f.database.Conn.Exec(`INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,default_device_id,card_json)
		VALUES($1,'srv_test',$2,'Harbor',$1||'_first',$3,'{"allowed_spaces":["*"]}')`, id, of.ID, memoryDevice); err != nil {
		t.Fatal(err)
	}
}

func (f rolesFixture) conversation(t *testing.T, of *User, id string) BotConversation {
	t.Helper()
	listed, err := f.database.BotConversations(f.ctx, of.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range listed {
		if one.ID == id {
			return one
		}
	}
	t.Fatalf("conversation %s isn't in %+v", id, listed)
	return BotConversation{}
}

func (f rolesFixture) tellBot(of *User, id, botID, conversationID, deviceID, text string, online bool) error {
	args, _ := json.Marshal(map[string]string{"session": conversationID, "bot_id": botID, "text": text})
	return f.database.QueueMessage(f.ctx, of.ID, QueuedMessage{ID: id, SessionID: conversationID, BotID: botID, TargetDeviceID: deviceID,
		FromDeviceID: deviceID, FromJKT: testkit.TestThumbprint, Op: OpBotMessage, Args: string(args), Proof: "proof", ComputerOnline: online}, nil)
}

func queueID(n int) string { return fmt.Sprintf("msg_%016d", n) }

// groupTalk makes the conversation a Bot has for a group, the only kind it has beside its own.
func (f rolesFixture) groupTalk(t *testing.T, of *User, id, botID string) {
	t.Helper()
	if _, err := f.database.Conn.Exec(`INSERT INTO owner_bot_conversations(owner_user_id,id,bot_id,group_id) VALUES($1,$2,$3,'grp_'||$2)`,
		of.ID, id, botID); err != nil {
		t.Fatal(err)
	}
}

func TestABotDoesOneJobAtATimeInItsChatAndInEachGroup(t *testing.T) {
	f := newRolesFixture(t, "bot_talks")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	sess := boundSession(f.crew.ID, "bot_talks_sid", "bot_talks_ref")
	sess.DeviceID = memoryDevice
	if err := f.database.CreateBoundSession(f.ctx, sess, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	f.bot(t, f.crew, "bot_talks")
	const talk = "bot_talks_first"
	f.groupTalk(t, f.crew, "talk_group", "bot_talks")
	long := "Please look at every invoice we sent this spring and say which are late\nand why"
	if err := f.tellBot(f.crew, queueID(1), "bot_talks", talk, memoryDevice, long, true); err != nil {
		t.Fatal(err)
	}
	if got := f.conversation(t, f.crew, talk); got.Title != "" || !strings.HasPrefix(got.LastText, "Please look at every invoice") || got.LastFrom != "you" || got.Unread {
		t.Fatalf("after its first message = %+v", got)
	}
	for n, conversationID := range []string{talk, "talk_group"} {
		if err := f.tellBot(f.crew, queueID(n+2), "bot_talks", conversationID, memoryDevice, "And this", true); err != nil {
			t.Fatal(err)
		}
	}

	// A device that still asks for a second chat gets nowhere.
	if err := f.tellBot(f.crew, queueID(9), "bot_talks", "talk_second", memoryDevice, "Hi", true); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("a message for a second chat = %v", err)
	}

	// Two programs reach for the chat's two messages. One gets its turn.
	var wait sync.WaitGroup
	took := make([]error, 2)
	for n := range took {
		wait.Go(func() { took[n] = f.database.TakeQueuedMessage(f.ctx, f.crew.ID, memoryDevice, queueID(n+1)) })
	}
	wait.Wait()
	if (took[0] == nil) == (took[1] == nil) || !errors.Is(errors.Join(took...), ErrBotBusy) {
		t.Fatalf("taking two messages of one chat = %v", took)
	}
	if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, memoryDevice, queueID(3)); err != nil {
		t.Fatalf("the group waited for the chat: %v", err)
	}

	// The same computer takes its message again after a start that didn't work out. Another one doesn't get it.
	if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, memoryDevice, queueID(3)); err != nil {
		t.Fatalf("taking a Bot's message again = %v", err)
	}
	if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, otherDevice, queueID(3)); !errors.Is(err, ErrOwnerSyncForbidden) {
		t.Fatalf("another computer took it = %v", err)
	}

	if err := f.tellBot(f.crew, queueID(4), "bot_talks", talk, otherDevice, "Hi", true); !errors.Is(err, ErrWrongComputer) {
		t.Fatalf("a message for another computer = %v", err)
	}
	if err := f.tellBot(f.crew, queueID(4), "bot_talks", talk, memoryDevice, "Hi", false); !errors.Is(err, ErrComputerOffline) {
		t.Fatalf("a message while the computer is off = %v", err)
	}
	if err := f.tellBot(f.crew, queueID(1), "bot_talks", talk, memoryDevice, long, false); err != nil {
		t.Fatalf("sending a known message again = %v", err)
	}
	if err := f.database.StopWaitingQueuedMessage(f.ctx, f.crew.ID, queueID(2)); !errors.Is(err, ErrNotForBots) {
		t.Fatalf("freeing a Bot's message = %v", err)
	}
	if err := f.database.MoveQueuedMessage(f.ctx, f.crew.ID, queueID(2), otherDevice, memoryDevice, testkit.TestThumbprint, `{"session":"bot_talks_first"}`, "proof"); !errors.Is(err, ErrNotForBots) {
		t.Fatalf("moving a Bot's message = %v", err)
	}
}

func TestABotHasOneChatAndItIsItsOwners(t *testing.T) {
	f := newRolesFixture(t, "bot_theirs")
	f.bot(t, f.crew, "bot_one")
	f.bot(t, f.crew, "bot_two")
	for range 2 {
		got, err := f.database.StartBotConversation(f.ctx, f.crew.ID, "bot_one")
		if err != nil || got.ID != "bot_one_first" || got.BotID != "bot_one" {
			t.Fatalf("a Bot's one chat = %+v, %v", got, err)
		}
	}
	if listed, err := f.database.BotConversations(f.ctx, f.crew.ID); err != nil || len(listed) != 1 {
		t.Fatalf("asking twice made %+v, %v", listed, err)
	}
	if _, err := f.database.StartBotConversation(f.ctx, f.rest.ID, "bot_one"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("another person's Bot = %v", err)
	}
	if _, err := f.database.ReadBotConversation(f.ctx, f.rest.ID, "bot_one_first"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("reading another person's chat = %v", err)
	}
	if _, err := f.database.Conn.Exec(`UPDATE owner_bots SET is_lead=true WHERE id='bot_one'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.Exec(`UPDATE owner_bots SET is_lead=true WHERE id='bot_two'`); err == nil {
		t.Fatal("a person got two lead Bots")
	}
}

func TestWhatWaitsForTheOwner(t *testing.T) {
	f := newRolesFixture(t, "bot_waits")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_waits")
	job := func(id, conversationID string) {
		t.Helper()
		if _, err := f.database.CreateBotJob(f.ctx, f.crew.ID, CreateBotJobInput{ID: id, BotID: "bot_waits", SessionID: conversationID, DeviceID: memoryDevice, Title: "Invoices"}); err != nil {
			t.Fatal(err)
		}
	}
	state := func(conversationID, want string) {
		t.Helper()
		if got := f.conversation(t, f.crew, conversationID); got.State != want {
			t.Fatalf("%s is %q, want %q", conversationID, got.State, want)
		}
	}
	waiting := func(kinds ...string) []WaitingItem {
		t.Helper()
		items, err := f.database.Waiting(f.ctx, f.crew.ID)
		if err != nil || len(items) != len(kinds) {
			t.Fatalf("waiting = %+v, %v; want %v", items, err, kinds)
		}
		for at, kind := range kinds {
			if items[at].Kind != kind {
				t.Fatalf("waiting[%d] = %+v, want %s", at, items[at], kind)
			}
		}
		return items
	}
	job("job_done", "talk_a")
	job("job_broken", "talk_b")
	state("talk_a", "working")

	asked, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{BotID: "bot_waits", JobID: "job_done", Action: "email.send", Summary: "Send it?"})
	if err != nil {
		t.Fatal(err)
	}
	state("talk_a", "waiting")
	if item := waiting("question")[0]; item.ID != asked.ID || item.ConversationID != "talk_a" || item.Question == nil {
		t.Fatalf("the question = %+v", item)
	}
	if _, err := f.database.Conn.Exec(`UPDATE owner_bot_questions SET expires_at=now()-interval '1 minute' WHERE id=$1`, asked.ID); err != nil {
		t.Fatal(err)
	}
	waiting()

	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_done", CompleteBotJobInput{ReportJSON: json.RawMessage(`{"done":"Sent six reminders"}`)}); err != nil {
		t.Fatal(err)
	}
	if item := waiting("finished")[0]; item.ID != "job_done" || item.Detail != "Sent six reminders" {
		t.Fatalf("the finished job = %+v", item)
	}
	state("talk_a", "idle")
	if err := f.database.SeenWaiting(f.ctx, f.rest.ID, "job_done"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("another person saw it: %v", err)
	}
	if err := f.database.SeenWaiting(f.ctx, f.crew.ID, "job_done"); err != nil {
		t.Fatal(err)
	}
	waiting()

	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_broken", CompleteBotJobInput{State: "failed", StopReason: "The site was down"}); err != nil {
		t.Fatal(err)
	}
	state("talk_b", "failed")
	waiting("failed")
	if _, err := f.database.ReadBotConversation(f.ctx, f.crew.ID, "talk_b"); err != nil {
		t.Fatal(err)
	}
	state("talk_b", "idle")
	waiting()
}

func TestABotsAnswerIsNewsUntilItIsRead(t *testing.T) {
	f := newRolesFixture(t, "bot_answers")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_answers")
	if _, err := f.database.StartBotConversation(f.ctx, f.crew.ID, "bot_answers"); err != nil {
		t.Fatal(err)
	}
	by := &StartedBy{BotID: "bot_answers", ConversationID: "bot_answers_first", RunID: "job_1"}
	for id, workspaceID := range map[string]string{"bot_answers_first": "bot:bot_answers", "chat_1": "w1"} {
		in := PutOwnerAgentSessionInput{ID: id, WorkspaceID: workspaceID, DeviceID: memoryDevice, EngineID: "claude"}
		if id == "chat_1" {
			in.StartedBy = by
		}
		if _, err := f.database.UpsertOwnerAgentSession(f.ctx, f.crew.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	document := json.RawMessage(`{"run":{"prompt":"Who is late?"},"events":[{"kind":"message","payload":{"text":"Two are late"}}]}`)
	turn := PutOwnerAgentTurnInput{ID: "turn_1", State: "completed", Document: document, TaintSources: json.RawMessage(`["library.read"]`), StartedAt: time.Now()}
	if _, err := f.database.PutOwnerAgentTurns(f.ctx, f.crew.ID, "bot_answers_first", []PutOwnerAgentTurnInput{turn}); err != nil {
		t.Fatal(err)
	}
	if got := f.conversation(t, f.crew, "bot_answers_first"); !got.Unread || got.LastFrom != "bot" || got.LastText != "Two are late" {
		t.Fatalf("after the answer = %+v", got)
	}
	if got, err := f.database.ReadBotConversation(f.ctx, f.crew.ID, "bot_answers_first"); err != nil || got.Unread {
		t.Fatalf("after reading it = %+v, %v", got, err)
	}

	listed, err := f.database.ListOwnerAgentSessions(f.ctx, f.crew.ID, "")
	if err != nil || len(listed) != 1 || listed[0].ID != "chat_1" || listed[0].StartedBy == nil || *listed[0].StartedBy != *by {
		t.Fatalf("Work's chats = %+v, %v", listed, err)
	}
	if listed, err = f.database.ListOwnerAgentSessions(f.ctx, f.crew.ID, "bot:bot_answers"); err != nil || len(listed) != 1 {
		t.Fatalf("the Bot's own = %+v, %v", listed, err)
	}
}
