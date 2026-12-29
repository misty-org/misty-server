package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestABotAnswersInItsGroup(t *testing.T) {
	f := newRolesFixture(t, "bot-group")
	asker, helper := f.twoBots(t)
	group, err := f.database.CreateBotGroup(f.ctx, f.crew.ID, CreateBotGroupInput{Name: "Release crew", BotIDs: []string{asker, helper}})
	if err != nil {
		t.Fatal(err)
	}
	talk, err := f.database.BotGroupConversation(f.ctx, f.crew.ID, group.ID, asker, "talk_first")
	if err != nil || talk.ID != "talk_first" || talk.GroupID != group.ID || talk.Title != "Release crew" {
		t.Fatalf("the Bot's conversation for the group = %+v, %v", talk, err)
	}
	again, err := f.database.BotGroupConversation(f.ctx, f.crew.ID, group.ID, asker, "talk_second")
	if err != nil || again.ID != "talk_first" {
		t.Fatalf("a second message goes to %+v, %v", again, err)
	}
	if other, err := f.database.BotGroupConversation(f.ctx, f.crew.ID, group.ID, helper, "talk_helper"); err != nil || other.ID != "talk_helper" {
		t.Fatalf("the other Bot's conversation = %+v, %v", other, err)
	}
	f.bot(t, f.crew, "bot_outside")
	if _, err := f.database.BotGroupConversation(f.ctx, f.crew.ID, group.ID, "bot_outside", "talk_outside"); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("a Bot that isn't in the group = %v", err)
	}
	if _, err := f.database.BotGroupConversation(f.ctx, f.rest.ID, group.ID, asker, "talk_theirs"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("somebody else's group = %v", err)
	}

	ends := func(id, session, state, report string) {
		t.Helper()
		f.botJob(t, f.crew, asker, id, func(in *CreateBotJobInput) { in.SessionID = session })
		in := CompleteBotJobInput{State: state, ReportJSON: json.RawMessage(report), TaintPrivate: true, TaintSources: json.RawMessage(`["space:` + f.space.ID + `"]`)}
		if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, id, in); err != nil {
			t.Fatal(err)
		}
		// Saying it again changes nothing, so the group hears it once.
		if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, id, in); err != nil {
			t.Fatal(err)
		}
	}
	said := func() []OwnerBotGroupMessage {
		t.Helper()
		messages, err := f.database.ListBotGroupMessages(f.ctx, f.crew.ID, group.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		return messages
	}
	ends("job_group", "talk_first", "completed", `{"done":"The poster\nis ready."}`)
	ends("job_elsewhere", "talk_elsewhere", "completed", `{"done":"Nothing to do with the group."}`)
	ends("job_broken", "talk_first", "failed", `{}`)
	messages := said()
	if len(messages) != 2 || messages[0].Body != "The poster\nis ready." || messages[0].SenderKind != "bot" || messages[0].SenderBotID != asker ||
		!messages[0].TaintPrivate || string(messages[0].TaintSources) != `["space:`+f.space.ID+`"]` || messages[1].Body != "I couldn't finish this." {
		t.Fatalf("the group = %+v", messages)
	}

	if _, err := f.database.UpdateBotGroup(f.ctx, f.crew.ID, group.ID, UpdateBotGroupInput{BotIDs: []string{helper, "bot_outside"}, ExpectedRevision: group.Revision}); err != nil {
		t.Fatal(err)
	}
	ends("job_left", "talk_first", "completed", `{"done":"I am not in it any more."}`)
	if len(said()) != 2 {
		t.Fatal("a Bot that left the group still posts there")
	}
}

func TestAChatAsksABot(t *testing.T) {
	f := newRolesFixture(t, "chat-asks")
	bot, helper := f.twoBots(t)
	chat := f.run(t, f.crew, "run_chat", "")
	asks := func(kind, runID string) (*OwnerBotExchange, error) {
		return f.database.CreateBotExchange(f.ctx, f.crew.ID, CreateBotExchangeInput{Kind: kind, ToBotID: helper, FromJobID: runID, DeviceID: memoryDevice, Prompt: "Look"})
	}
	exchange, err := asks("delegate", chat.ID)
	if err != nil || exchange.FromBotID != "" || exchange.EffectiveMode == "" || exchange.State != "queued" {
		t.Fatalf("a chat's exchange = %+v, %v", exchange, err)
	}
	listed, err := f.database.ListBotExchanges(f.ctx, f.crew.ID, helper, 0)
	if err != nil || !slices.ContainsFunc(listed, func(one OwnerBotExchange) bool { return one.ID == exchange.ID }) {
		t.Fatalf("the Bot's exchanges = %+v, %v", listed, err)
	}

	// Its helper belongs to the chat's family, and what it answers comes back to the chat, which is no Bot.
	f.botJob(t, f.crew, helper, "job_helps", func(in *CreateBotJobInput) { in.DeviceID = otherDevice })
	helps := f.botRun(t, f.crew, helper, "job_helps", func(in *StartRunInput) { in.DeviceID, in.ExchangeID = otherDevice, exchange.ID })
	if helps.RootRunID != chat.ID || helps.Depth != 1 {
		t.Fatalf("the Bot's run = %+v", helps)
	}
	answer := func(id, botID, inArgs string) error {
		args, _ := json.Marshal(map[string]string{"session": chat.SessionID, "bot_id": inArgs, "exchange_id": exchange.ID})
		return f.database.QueueMessage(f.ctx, f.crew.ID, QueuedMessage{ID: id, SessionID: chat.SessionID, BotID: botID, TargetDeviceID: memoryDevice,
			FromDeviceID: otherDevice, FromJKT: testkit.TestThumbprint, Op: OpBotAnswer, Args: string(args), Proof: "proof", OriginKind: "bot", OriginBotID: helper}, nil)
	}
	if err := answer(queueID(1), "", ""); err != nil {
		t.Fatalf("an answer to a chat = %v", err)
	}
	if err := answer(queueID(2), "", bot); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("an answer that is signed for a Bot and sent to a chat = %v", err)
	}

	if _, err := asks("ask", ""); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("nobody asks = %v", err)
	}
	if _, err := asks("ask", "run_nowhere"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("an unknown chat asks = %v", err)
	}
	f.confirmDevice(t, f.rest, memoryDevice)
	theirs := f.run(t, f.rest, "run_theirs", "")
	if _, err := asks("ask", theirs.ID); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("somebody else's chat asks = %v", err)
	}
	f.botJob(t, f.crew, bot, "job_poses", nil)
	f.botRun(t, f.crew, bot, "job_poses", nil)
	if _, err := asks("ask", "job_poses"); !errors.Is(err, ErrOwnerSyncForbidden) {
		t.Fatalf("a Bot that asks as a chat = %v", err)
	}
	second := f.run(t, f.crew, "run_second", f.run(t, f.crew, "run_first", chat.ID).ID)
	if _, err := asks("delegate", second.ID); !errors.Is(err, ErrBotDelegationDepth) {
		t.Fatalf("a third level = %v", err)
	}
	if _, err := asks("ask", second.ID); err != nil {
		t.Fatalf("a question from the second level = %v", err)
	}
	if err := f.database.StopRun(f.ctx, f.crew.ID, chat.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := asks("ask", chat.ID); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("a stopped chat asks = %v", err)
	}
}
