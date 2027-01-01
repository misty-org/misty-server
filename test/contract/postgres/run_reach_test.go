package db

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// inside is what the queries behind a run's request run with, when nothing about the request itself matters.
func (f rolesFixture) inside(run *OwnerRun) context.Context {
	return WithRunAccess(WithBotActor(f.ctx, BotActor{BotID: run.BotID, RunID: run.ID}), NewRunAccess(run))
}

func TestARunOfOneSpaceRemembersOnlyThatSpace(t *testing.T) {
	f := newRolesFixture(t, "reach-memory")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	learn := func(statement string, space *Space, by *User) string {
		t.Helper()
		channel, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, space.ID, "launch", nil)
		if err != nil {
			t.Fatal(err)
		}
		said, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, by.ID, space.ID, channel.ID, []MessageSpan{{Type: "text", Text: statement}}, nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if f.learn(t, by, space.ID, statement, MemorySource{Kind: "channel", PlaceID: channel.ID, ItemID: said.ID}, "") != 1 {
			t.Fatalf("%q taught nothing", statement)
		}
		var id string
		if err := f.database.Conn.QueryRow(`SELECT id FROM memory_facts WHERE statement=$1`, statement).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if _, err := f.database.UpdateMemoryRefresh(f.ctx, f.crew.ID, MemoryRefreshPatch{Now: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.StartMemoryRefresh(f.ctx, f.crew.ID, memoryDevice); err != nil {
		t.Fatal(err)
	}
	here, there, hidden := learn("Acme launches here in January", f.space, f.crew), learn("Acme launches there in March", other, f.crew), learn("Acme launches again in June", other, f.crew)
	// Taken back from the Space, it is still about that Space.
	private := true
	if _, err := f.database.UpdateMemoryFact(f.ctx, f.crew.ID, hidden, MemoryFactPatch{Private: &private}); err != nil {
		t.Fatal(err)
	}
	fact, err := f.database.RememberFact(f.ctx, f.crew.ID, NewMemoryFact{Statement: "Acme is my favourite", About: []MemorySubject{{Kind: "project", Name: "Acme"}}})
	if err != nil {
		t.Fatal(err)
	}
	mine := fact.ID

	limited, free := f.run(t, f.crew, "run_one", "", f.space.ID), f.run(t, f.crew, "run_all", "")
	none, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_none", Kind: "agent", DeviceID: memoryDevice, Given: testkit.GivenIn([]string{})})
	if err != nil {
		t.Fatal(err)
	}
	recalls := func(run *OwnerRun) []string {
		t.Helper()
		hits, err := f.database.RecallMemory(f.inside(run), f.crew.ID, run.SpaceIDs, "", "when does Acme launch, my favourite", 8)
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{}
		for _, hit := range hits {
			lines = append(lines, hit.Line)
		}
		return lines
	}
	if lines := recalls(free); !teaches(lines, "January") || !teaches(lines, "March") || !teaches(lines, "June") || !teaches(lines, "favourite") {
		t.Fatalf("a run of every Space recalls %v", lines)
	}
	if lines := recalls(limited); !teaches(lines, "January") || teaches(lines, "March") || teaches(lines, "June") || !teaches(lines, "favourite") {
		t.Fatalf("a run of one Space recalls %v", lines)
	}
	if lines := recalls(none.Run); teaches(lines, "January") || teaches(lines, "March") || !teaches(lines, "favourite") {
		t.Fatalf("a run of no Space recalls %v", lines)
	}
	for _, id := range []string{there, hidden} {
		if err := f.database.ForgetMemoryFact(f.inside(limited), f.crew.ID, id, true); !errors.Is(err, ErrMemoryNotFound) {
			t.Fatalf("a run of one Space forgets another's = %v", err)
		}
	}
	for _, id := range []string{here, mine} {
		if err := f.database.ForgetMemoryFact(f.inside(limited), f.crew.ID, id, true); err != nil {
			t.Fatalf("forgetting what it may see = %v", err)
		}
	}
	if err := f.database.ForgetMemoryFact(f.ctx, f.crew.ID, there, true); err != nil {
		t.Fatalf("its owner forgets it = %v", err)
	}
}

func TestARunOfOneSpaceSeesOnlyChatsAboutIt(t *testing.T) {
	f := newRolesFixture(t, "reach-past")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	for id, spaceID := range map[string]string{"sess_here": f.space.ID, "sess_there": other.ID, "sess_nowhere": ""} {
		run, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_" + id, Kind: "agent", SessionID: id, DeviceID: memoryDevice, Given: permit.Open()})
		if err != nil {
			t.Fatal(err)
		}
		if spaceID != "" {
			f.exec(t, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private,source_kind) VALUES($1,$2,'tasks','',false,'')`, run.Run.RootRunID, spaceID)
		}
		f.chat(t, f.crew, id, "Rocket "+id, "How is the rocket?", "The rocket is fine.")
	}
	limited, free := f.run(t, f.crew, "run_one", "", f.space.ID), f.run(t, f.crew, "run_all", "")
	past := func(run *OwnerRun) (titles []string) {
		t.Helper()
		hits, err := f.database.RecallMemory(f.inside(run), f.crew.ID, run.SpaceIDs, "", "rocket", 8)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range hits {
			titles = append(titles, hit.Line)
		}
		return titles
	}
	if lines := past(free); !teaches(lines, "sess_here") || !teaches(lines, "sess_there") || !teaches(lines, "sess_nowhere") {
		t.Fatalf("a run of every Space finds %v", lines)
	}
	if lines := past(limited); !teaches(lines, "sess_here") || teaches(lines, "sess_there") || !teaches(lines, "sess_nowhere") {
		t.Fatalf("a run of one Space finds %v", lines)
	}
	brief, err := f.database.MemoryBrief(f.inside(limited), f.crew.ID, limited.SpaceIDs, "sess_new", "Hello", false)
	if err != nil {
		t.Fatal(err)
	}
	recent := []string{}
	for _, hit := range brief.Recent {
		recent = append(recent, hit.Line)
	}
	if !teaches(recent, "sess_here") || teaches(recent, "sess_there") {
		t.Fatalf("a run of one Space starts with %v", recent)
	}
	opened := func(ctx context.Context, sessionID string) error {
		var id string
		if err := f.database.Conn.QueryRow(`SELECT id FROM memory_events WHERE owner_user_id=$1 AND source_id=$2`, f.crew.ID, sessionID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		_, err := f.database.MemoryEvent(ctx, f.crew.ID, id)
		return err
	}
	if err := opened(f.inside(limited), "sess_there"); !errors.Is(err, ErrMemoryNotFound) {
		t.Fatalf("a run of one Space opens a chat about another = %v", err)
	}
	if err := errors.Join(opened(f.inside(limited), "sess_here"), opened(f.inside(limited), "sess_nowhere"), opened(f.inside(free), "sess_there"), opened(f.ctx, "sess_there")); err != nil {
		t.Fatalf("opening what they may see = %v", err)
	}
}

func TestAChatMayMendItsOwnComment(t *testing.T) {
	f := newRolesFixture(t, "reach-comment")
	f.confirmDevice(t, f.crew, memoryDevice)
	title := "Paint it"
	home := f.home(t)
	task := f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: &title})
	turn := func(id, sessionID, parentID string) *OwnerRun {
		t.Helper()
		started, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: id, Kind: "agent", SessionID: sessionID, ParentRunID: parentID, DeviceID: memoryDevice, Given: permit.Open()})
		if err != nil {
			t.Fatal(err)
		}
		return started.Run
	}
	first, second := turn("run_1", "chat_a", ""), turn("run_2", "chat_a", "")
	child, stranger := turn("run_3", "chat_child", "run_1"), turn("run_4", "chat_b", "")
	body := "Red"
	comment, err := f.database.CreateSpaceTaskComment(f.inside(first), f.crew.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	human, err := f.database.CreateSpaceTaskComment(f.ctx, f.crew.ID, f.space.ID, task.ID, SpaceTaskCommentInput{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	mend := func(run *OwnerRun, commentID, text string) error {
		changed, err := f.database.UpdateSpaceTaskComment(f.inside(run), f.crew.ID, f.space.ID, commentID, SpaceTaskCommentInput{Body: text})
		if err == nil && (changed.Body != text || !changed.CanEdit) {
			t.Errorf("after %s mended it = %+v", run.ID, changed)
		}
		return err
	}
	if err := errors.Join(mend(first, comment.ID, "Blue"), mend(second, comment.ID, "Green"), mend(child, comment.ID, "White")); err != nil {
		t.Fatalf("a chat and its family mend their comment = %v", err)
	}
	if mend(stranger, comment.ID, "Black") == nil {
		t.Fatal("another chat changed the comment")
	}
	if mend(second, human.ID, "Black") == nil {
		t.Fatal("a chat changed a person's comment")
	}
	detail, err := f.database.SpaceTaskDetail(f.inside(second), f.crew.ID, f.space.ID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, shown := range detail.Comments {
		if shown.CanEdit != (shown.ID == comment.ID) {
			t.Errorf("comment %s can be edited: %v", shown.ID, shown.CanEdit)
		}
	}
}

func TestAnyoneInASharedWorkspaceOrdersAndCancels(t *testing.T) {
	f := newRolesFixture(t, "reach-queue")
	f.confirmDevice(t, f.owner, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	ws, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, NewSharedWorkspace{ID: "sw_reach", Name: "Repo",
		RepoURL: "https://github.com/acme/queue.git", BaseBranch: "main", Branch: "misty/shared/reach", EngineID: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.JoinShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice, SharedProgress{DeviceID: memoryDevice, ProjectReady: true, SetupVersion: 1, AgentReady: true}); err != nil {
		t.Fatal(err)
	}
	chat, err := f.database.StartSharedChat(f.ctx, f.owner.ID, f.space.ID, ws.ID, "sc_reach", "Feature")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"st_1", "st_2", "st_3"} {
		if _, err := f.database.AskShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, id, chat.ID, "Do "+id); err != nil {
			t.Fatal(err)
		}
	}
	order := []string{"st_3", "st_1", "st_2"}
	// Someone of the Space who never joined may only look.
	if err := f.database.OrderSharedQueue(f.ctx, f.crew.ID, f.space.ID, ws.ID, order); !errors.Is(err, ErrSharedNotReady) {
		t.Fatalf("ordering without joining = %v", err)
	}
	if err := f.database.CancelShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, "st_1"); !errors.Is(err, ErrSharedNotReady) {
		t.Fatalf("canceling without joining = %v", err)
	}
	// They joined, and their computer is still setting up.
	if _, err := f.database.JoinShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice, SharedProgress{DeviceID: otherDevice}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.OrderSharedQueue(f.ctx, f.crew.ID, f.space.ID, ws.ID, order); err != nil {
		t.Fatalf("ordering while setting up = %v", err)
	}
	if err := f.database.CancelShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, "st_1"); err != nil {
		t.Fatalf("canceling while setting up = %v", err)
	}
	queue, err := f.database.SharedQueue(f.ctx, f.owner.ID, f.space.ID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	waiting := []string{}
	for _, turn := range queue {
		if turn.State == "queued" {
			waiting = append(waiting, turn.ID)
		}
	}
	if !slices.Equal(waiting, []string{"st_3", "st_2"}) {
		t.Fatalf("the queue = %v", waiting)
	}
	if _, err := f.database.AskShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, "st_4", chat.ID, "Me too"); !errors.Is(err, ErrSharedNotReady) {
		t.Fatalf("asking while setting up = %v", err)
	}
}
