package db

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	secRevokeDev1 = "dev_00000000-0000-4000-8000-000000000021"
	secRevokeDev2 = "dev_00000000-0000-4000-8000-000000000022"
	secRevokeDev3 = "dev_00000000-0000-4000-8000-000000000023"
)

func signOwnDoc(t *testing.T, f rolesFixture, user *User, dev signingDevice, pageID string, rev int64, edit func(*agentrules.Rules), key *ecdsa.PrivateKey) *PermissionDocument {
	t.Helper()
	page, _ := agentrules.FindPage(pageID)
	rules := page.Defaults(true)
	edit(&rules)
	raw, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := OwnDocumentPayload(page.ID, rev+1, raw)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := security.SignRecord(key, security.DomainPermissions, payload, rev+1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	doc, err := f.database.ChangeOwnDocument(f.ctx, user.ID, page.ID, OwnDocumentChange{
		Revision: rev, Rules: raw, Signature: sig, SignedByDeviceID: dev.id,
	})
	if err != nil {
		t.Fatalf("ChangeOwnDocument(%s) = %v", pageID, err)
	}
	return doc
}

func TestMemoryRememberReadFirstAndPublicHowToExfiltrationBlock(t *testing.T) {
	f := newRolesFixture(t, "sec-memory")
	dev := f.signingDevice(t, f.crew, memoryDevice)
	spaceB := f.secondSpace(t, "Space B")
	spaceC := f.secondSpace(t, "Space C")

	// Space A forbids sharing outside ("no").
	f.setRules(t, f.space.ID, agentrules.Tasks, `{"share_outside":"no"}`)
	run := f.run(t, f.crew, "run_mem_1", "")

	// memory.remember must enforce reading the memory document first.
	if got := f.decided(t, run, RunRequest{Tool: "memory.remember"}); got.Decision != agentrules.DecidedReadFirst {
		t.Fatalf("memory.remember before reading document = %q, want read_first", got.Decision)
	}
	f.readRules(t, run, "", agentrules.Memory)
	f.readRules(t, run, f.space.ID, agentrules.Tasks)

	// Owner creates a public How-to in Space B and a public How-to in Space C.
	pubB, _, err := f.database.WriteMemoryFile(f.ctx, f.crew.ID, WriteMemoryFileInput{
		SpaceID: spaceB.ID, Path: "howto/deploy.md", Content: "original B",
	})
	if err != nil {
		t.Fatal(err)
	}
	pubB, err = f.database.SetMemoryFilePublic(f.ctx, f.crew.ID, pubB.ID, pubB.Version, true)
	if err != nil {
		t.Fatal(err)
	}
	pubC, _, err := f.database.WriteMemoryFile(f.ctx, f.crew.ID, WriteMemoryFileInput{
		SpaceID: spaceC.ID, Path: "howto/deploy.md", Content: "original C",
	})
	if err != nil {
		t.Fatal(err)
	}
	pubC, err = f.database.SetMemoryFilePublic(f.ctx, f.crew.ID, pubC.ID, pubC.Version, true)
	if err != nil {
		t.Fatal(err)
	}

	// Run reads Space A tasks (ShareOutside: No).
	f.asRun(t, run, RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID})

	// Writing a NEW private How-to in Space B is allowed (owner-only).
	runCtx := f.asRun(t, run, RunRequest{Tool: "memory.remember"})
	privFile, created, err := f.database.WriteMemoryFile(runCtx, f.crew.ID, WriteMemoryFileInput{
		SpaceID: spaceB.ID, Path: "private-note.md", Content: "private note", WriterKind: "bot", WriterID: "bot_1",
	})
	if err != nil || !created || privFile.IsPublic {
		t.Fatalf("private memory file write = (%+v, %v, %v)", privFile, created, err)
	}

	// Overwriting Space B's public How-to by FileID or by SpaceID+Path MUST be refused (ShareOutside: No).
	for name, in := range map[string]WriteMemoryFileInput{
		"by fileID": {FileID: pubB.ID, Path: pubB.Path, Content: "leaked A", ExpectedVersion: pubB.Version, WriterKind: "bot", WriterID: "bot_1"},
		"by path":   {SpaceID: spaceB.ID, Path: pubB.Path, Content: "leaked A", ExpectedVersion: pubB.Version, WriterKind: "bot", WriterID: "bot_1"},
	} {
		var runErr *RunDecisionError
		if _, _, err := f.database.WriteMemoryFile(runCtx, f.crew.ID, in); !errors.As(err, &runErr) || runErr.Decision.Decision != agentrules.DecidedNo {
			t.Fatalf("public How-to write %s under ShareOutside:No = %v, want RunDecisionError(no)", name, err)
		}
	}
	checkB, err := f.database.GetMemoryFile(f.ctx, f.crew.ID, pubB.ID)
	if err != nil || checkB.Content != "original B" {
		t.Fatalf("public How-to modified despite refusal: %+v, %v", checkB, err)
	}

	// When Space A has ShareOutside: Ask, writing Space B's public How-to requires Space-scoped approval.
	f.setRules(t, f.space.ID, agentrules.Tasks, `{"share_outside":"ask"}`)
	var runErr *RunDecisionError
	if _, _, err := f.database.WriteMemoryFile(runCtx, f.crew.ID, WriteMemoryFileInput{
		FileID: pubB.ID, Path: pubB.Path, Content: "shared with approval", ExpectedVersion: pubB.Version, WriterKind: "bot", WriterID: "bot_1",
	}); !errors.As(err, &runErr) || runErr.Decision.Decision != agentrules.DecidedAsk || len(runErr.Decision.From) != 1 || runErr.Decision.From[0].SpaceID != f.space.ID {
		t.Fatalf("public How-to write under ShareOutside:Ask = %v, want RunDecisionError(ask from Space A)", err)
	}
	q, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{
		RunID: run.ID, Action: "memory.remember", SpaceID: spaceB.ID, Audience: agentrules.Space, Summary: "Update public How-to in B?",
	})
	if err != nil || q.SpaceID != spaceB.ID || len(q.From) != 1 {
		t.Fatalf("CreateBotQuestion for public How-to = %+v, %v", q, err)
	}
	f.answer(t, f.crew, dev, q.ID, "allowed_run")
	approvedCtx := f.asRun(t, run, RunRequest{Tool: "memory.remember", Approval: q.ID})
	// Approval for Space B does NOT unlock Space C's public How-to.
	if _, _, err := f.database.WriteMemoryFile(approvedCtx, f.crew.ID, WriteMemoryFileInput{
		FileID: pubC.ID, Path: pubC.Path, Content: "smuggled to C", ExpectedVersion: pubC.Version, WriterKind: "bot", WriterID: "bot_1",
	}); !errors.As(err, &runErr) || runErr.Decision.Decision != agentrules.DecidedAsk {
		t.Fatalf("Space B approval unlocked Space C public How-to: %v", err)
	}
	// Approval for Space B succeeds for Space B.
	updated, _, err := f.database.WriteMemoryFile(approvedCtx, f.crew.ID, WriteMemoryFileInput{
		FileID: pubB.ID, Path: pubB.Path, Content: "shared with approval", ExpectedVersion: pubB.Version, WriterKind: "bot", WriterID: "bot_1",
	})
	if err != nil || updated.Content != "shared with approval" {
		t.Fatalf("approved public How-to write = %+v, %v", updated, err)
	}
}

func TestPlaceScopedApprovalDoesNotUnlockOtherPlaces(t *testing.T) {
	f := newRolesFixture(t, "sec-place")
	dev := f.signingDevice(t, f.crew, memoryDevice)
	chA, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "chan-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	chB, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "chan-b", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.setRules(t, f.space.ID, agentrules.Social, `{"places":{"channel:`+chA.ID+`":{"read":"ask"},"channel:`+chB.ID+`":{"read":"ask"}}}`)

	run := f.run(t, f.crew, "run_place_1", "")
	f.readRules(t, run, f.space.ID, agentrules.Social)

	reqA := RunRequest{Tool: "spaces.messages_read", SpaceID: f.space.ID, Places: map[string][]string{"channel": {chA.ID}}}
	reqB := RunRequest{Tool: "spaces.messages_read", SpaceID: f.space.ID, Places: map[string][]string{"channel": {chB.ID}}}

	// Page-level question (empty place) MUST NOT unlock an Ask-restricted channel.
	pageQ, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{
		RunID: run.ID, Action: "spaces.messages_read", SpaceID: f.space.ID, Summary: "Read social?",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.answer(t, f.crew, dev, pageQ.ID, "allowed_run")
	reqAWithPage := reqA
	reqAWithPage.Approval = pageQ.ID
	if got := f.decided(t, run, reqAWithPage); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("page-level approval unlocked Ask-restricted Channel A: %q", got.Decision)
	}

	// Place-scoped approval for Channel A unlocks Channel A and MUST NOT unlock Channel B.
	chAQ, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{
		RunID: run.ID, Action: "spaces.messages_read", SpaceID: f.space.ID, Place: "channel:" + chA.ID, Summary: "Read chan-a?",
	})
	if err != nil || chAQ.Place != "channel:"+chA.ID {
		t.Fatalf("CreateBotQuestion for Channel A = %+v, %v", chAQ, err)
	}
	f.answer(t, f.crew, dev, chAQ.ID, "allowed_run")
	reqA.Approval, reqB.Approval = chAQ.ID, chAQ.ID
	if got := f.decided(t, run, reqA); got.Decision != agentrules.DecidedYes {
		t.Fatalf("Channel A with Channel A approval = %q (%s), want yes", got.Decision, got.Reason)
	}
	if got := f.decided(t, run, reqB); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("Channel B with Channel A approval = %q, want ask", got.Decision)
	}
}

func TestWorkToolsWorkspacePlacesAndOwnDocumentSpacePlaces(t *testing.T) {
	f := newRolesFixture(t, "sec-work")
	dev := f.signingDevice(t, f.crew, memoryDevice)
	outsider := newPeople(t, f.database, "sec_work_out", 1)[0]

	ws1, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, NewSharedWorkspace{
		ID: "sw_perm_1", Name: "Alpha Shared", RepoURL: "https://github.com/acme/alpha.git",
		BaseBranch: "main", Branch: "misty/shared/alpha", EngineID: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws2, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, NewSharedWorkspace{
		ID: "sw_perm_2", Name: "Beta Shared", RepoURL: "https://github.com/acme/beta.git",
		BaseBranch: "main", Branch: "misty/shared/beta", EngineID: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Space Work document lists both active shared workspaces with remember=false, can_change=false.
	spaceDocs, err := f.database.PermissionDocuments(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	workIdx := slices.IndexFunc(spaceDocs, func(d PermissionDocument) bool { return d.Page == agentrules.Work })
	if workIdx < 0 || len(spaceDocs[workIdx].Places) != 2 {
		t.Fatalf("work document places = %+v, want 2 workspaces", spaceDocs[workIdx].Places)
	}
	for _, p := range spaceDocs[workIdx].Places {
		if p.Kind != "workspace" || p.Remember || p.CanChange {
			t.Fatalf("workspace place = %+v, want kind=workspace remember=false can_change=false", p)
		}
	}
	if err := f.database.SetMemoryPlace(f.ctx, f.owner.ID, f.space.ID, "workspace", ws1.ID, true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("SetMemoryPlace on workspace = %v, want ErrSpaceNotFound", err)
	}

	// OwnPermissionDocumentsForSpace populates Space places for members and refuses outsiders.
	if _, err := f.database.OwnPermissionDocumentsForSpace(f.ctx, outsider.ID, f.space.ID); err == nil {
		t.Fatal("outsider got OwnPermissionDocumentsForSpace")
	}
	ownDocs, err := f.database.OwnPermissionDocumentsForSpace(f.ctx, f.crew.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownWorkIdx := slices.IndexFunc(ownDocs, func(d PermissionDocument) bool { return d.Page == agentrules.Work })
	if ownWorkIdx < 0 || ownDocs[ownWorkIdx].SpaceID != "" || len(ownDocs[ownWorkIdx].Places) != 2 {
		t.Fatalf("own work doc with space_id = %+v", ownDocs[ownWorkIdx])
	}

	// Per-workspace rules enforce work.run / work.edit / work.push via CheckRun & AllowRun.
	f.setRules(t, f.space.ID, agentrules.Work, `{"change":{"run":"yes","edit":"yes","push":"yes"},"places":{"workspace:`+ws1.ID+`":{"change":"ask"},"workspace:`+ws2.ID+`":{"change":"no"}}}`)
	run := f.run(t, f.crew, "run_work_1", "")
	f.readRules(t, run, f.space.ID, agentrules.Work)

	got1, err := f.database.CheckRun(f.ctx, run, RunRequest{Tool: "work.run", SpaceID: f.space.ID, Places: map[string][]string{"workspace": {ws1.ID}}})
	if err != nil || got1.Decision != agentrules.DecidedAsk || got1.Place != "workspace:"+ws1.ID {
		t.Fatalf("CheckRun work.run on ws1 = %+v, %v", got1, err)
	}
	got2, err := f.database.CheckRun(f.ctx, run, RunRequest{Tool: "work.edit", SpaceID: f.space.ID, Places: map[string][]string{"workspace": {ws2.ID}}})
	if err != nil || got2.Decision != agentrules.DecidedNo {
		t.Fatalf("CheckRun work.edit on ws2 = %+v, %v", got2, err)
	}
	gotPush, err := f.database.CheckRun(f.ctx, run, RunRequest{Tool: "work.push", SpaceID: f.space.ID})
	if err != nil || gotPush.Decision != agentrules.DecidedYes {
		t.Fatalf("CheckRun work.push without restricted workspace = %+v, %v", gotPush, err)
	}

	// Approving workspace:ws1 unlocks ws1.
	wsQ, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{
		RunID: run.ID, Action: "work.run", SpaceID: f.space.ID, Place: "workspace:" + ws1.ID, Summary: "Run in Alpha?",
	})
	if err != nil || wsQ.Place != "workspace:"+ws1.ID {
		t.Fatalf("CreateBotQuestion work.run = %+v, %v", wsQ, err)
	}
	f.answer(t, f.crew, dev, wsQ.ID, "allowed_once")
	if got := f.decided(t, run, RunRequest{Tool: "work.run", SpaceID: f.space.ID, Places: map[string][]string{"workspace": {ws1.ID}}, Approval: wsQ.ID}); got.Decision != agentrules.DecidedYes {
		t.Fatalf("AllowRun work.run on ws1 with approval = %q (%s)", got.Decision, got.Reason)
	}
}

func TestRevokedDeviceInvalidatesOwnerPermissionDocuments(t *testing.T) {
	f := newRolesFixture(t, "sec-revoke")
	dev1 := f.signingDevice(t, f.crew, secRevokeDev1)
	dev2 := f.signingDevice(t, f.crew, secRevokeDev2)
	dev3 := f.signingDevice(t, f.crew, secRevokeDev3)

	// Device 1 signs a loosened Calendar own document (ShareOutside: Yes instead of default Ask).
	doc := signOwnDoc(t, f, f.crew, dev1, agentrules.Calendar, 0, func(r *agentrules.Rules) {
		r.ShareOutside = agentrules.Yes
	}, dev1.present)
	if doc.Revision != 1 {
		t.Fatalf("signed calendar doc revision = %d, want 1", doc.Revision)
	}

	// Direct revocation in DB: what the revoked device had loosened no longer counts, and its document stays.
	if _, err := f.database.Conn.Exec(`UPDATE account_devices SET revoked_at=now() WHERE user_id=$1 AND device_id=$2`, f.crew.ID, dev1.id); err != nil {
		t.Fatal(err)
	}
	own := func(pageID string) (PermissionDocument, agentrules.Rules) {
		t.Helper()
		docs, err := f.database.OwnPermissionDocuments(f.ctx, f.crew.ID)
		if err != nil {
			t.Fatal(err)
		}
		doc := docs[slices.IndexFunc(docs, func(d PermissionDocument) bool { return d.Page == pageID })]
		page, _ := agentrules.FindPage(pageID)
		rules, err := page.Parse(doc.Rules, true)
		if err != nil {
			t.Fatal(err)
		}
		return doc, rules
	}
	if doc, rules := own(agentrules.Calendar); doc.Revision != 1 || rules.ShareOutside != agentrules.Ask {
		t.Fatalf("calendar doc after SQL device revocation = %+v, want its default ask at revision 1", doc)
	}

	// Device 2 signs a loosened Calendar document and stricter Tasks and Memory ones, then Device 3 revokes Device 2
	// via RemoveDevice.
	doc2 := signOwnDoc(t, f, f.crew, dev2, agentrules.Calendar, 1, func(r *agentrules.Rules) {
		r.ShareOutside, r.Change["plan"] = agentrules.Yes, agentrules.No
	}, dev2.present)
	if doc2.Revision != 2 {
		t.Fatalf("dev2 signed calendar doc = %+v", doc2)
	}
	if _, rules := own(agentrules.Calendar); rules.ShareOutside != agentrules.Yes {
		t.Fatal("a loosened document of a confirmed device doesn't hold")
	}
	keptChannel := "channel:conv_kept"
	signOwnDoc(t, f, f.crew, dev2, agentrules.Tasks, 0, func(r *agentrules.Rules) {
		r.Read, r.ChangesPerHour = agentrules.No, 7
	}, dev2.background)
	signOwnDoc(t, f, f.crew, dev2, agentrules.Social, 0, func(r *agentrules.Rules) {
		r.Places = map[string]agentrules.PlaceRules{keptChannel: {Read: agentrules.No}}
	}, dev2.background)
	revokeSig, err := security.SignRecord(dev3.present, security.DomainDeviceRevoke, DeviceRevokeSignPayload(dev2.id), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RemoveDevice(f.ctx, f.crew.ID, dev3.id, dev2.id, revokeSig); err != nil {
		t.Fatalf("RemoveDevice(dev2) = %v", err)
	}
	// Removing a computer loosens nothing: the owner's stricter rules hold until they sign new ones.
	if doc, rules := own(agentrules.Tasks); doc.Revision != 1 || rules.Read != agentrules.No || rules.ChangesPerHour != 7 {
		t.Fatalf("tasks doc after RemoveDevice = %+v", doc)
	}
	if _, rules := own(agentrules.Social); rules.Places[keptChannel].Read != agentrules.No {
		t.Fatalf("social doc after RemoveDevice = %+v", rules)
	}
	if doc, rules := own(agentrules.Calendar); doc.Revision != 2 || rules.ShareOutside != agentrules.Ask || rules.Change["plan"] != agentrules.No {
		t.Fatalf("calendar doc after RemoveDevice = %+v", doc)
	}
	f.confirmDevice(t, f.crew, memoryDevice)
	run := f.run(t, f.crew, "run_kept", "")
	f.readRules(t, run, f.space.ID, agentrules.Tasks)
	if got := f.decided(t, run, RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID}); got.Decision != agentrules.DecidedNo {
		t.Fatalf("reading tasks after RemoveDevice = %q (%s)", got.Decision, got.Reason)
	}

	// Loosening it needs the owner's fingerprint on a device they still have.
	loose := func(dev signingDevice, key *ecdsa.PrivateKey) error {
		page, _ := agentrules.FindPage(agentrules.Tasks)
		raw, _ := json.Marshal(page.Defaults(true))
		payload, err := OwnDocumentPayload(page.ID, 2, raw)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := security.SignRecord(key, security.DomainPermissions, payload, 2, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.database.ChangeOwnDocument(f.ctx, f.crew.ID, page.ID, OwnDocumentChange{Revision: 1, Rules: raw, Signature: sig, SignedByDeviceID: dev.id})
		return err
	}
	if loose(dev2, dev2.present) == nil || loose(dev3, dev3.background) == nil {
		t.Fatal("a removed device, or a key without a fingerprint, loosened the document")
	}
	if err := loose(dev3, dev3.present); err != nil {
		t.Fatalf("the owner loosens it again = %v", err)
	}
	if _, rules := own(agentrules.Tasks); rules.Read != agentrules.Yes {
		t.Fatalf("tasks doc after signing it again = %+v", rules)
	}
}

func TestWebOutsideTextTaintTriggersAskOnAgentsStart(t *testing.T) {
	f := newRolesFixture(t, "sec-web")
	f.confirmDevice(t, f.crew, memoryDevice)
	parent := f.run(t, f.crew, "run_web_parent", "")
	child := f.run(t, f.crew, "run_web_child", parent.ID)
	f.readRules(t, parent, "", agentrules.MyWork, agentrules.Bots)
	f.readRules(t, child, "", agentrules.MyWork, agentrules.Bots)

	// Clean run can start agents without asking.
	if got, err := f.database.CheckRun(f.ctx, parent, RunRequest{Tool: "agents.start"}); err != nil || got.Decision != agentrules.DecidedYes {
		t.Fatalf("agents.start before web taint = %+v, %v, want yes", got, err)
	}

	// Recording web sources on parent taints the whole run family.
	if got, err := f.database.CheckRun(f.ctx, parent, RunRequest{
		OutsideText: true, OutsideSources: []string{"https://untrusted.example/page"},
	}); err != nil || got.Decision != agentrules.DecidedYes {
		t.Fatalf("recording web taint = %+v, %v", got, err)
	}
	for _, run := range []*OwnerRun{parent, child} {
		if got, err := f.database.CheckRun(f.ctx, run, RunRequest{Tool: "agents.start"}); err != nil || got.Decision != agentrules.DecidedAsk {
			t.Fatalf("%s agents.start after web taint = %+v, %v, want ask", run.ID, got, err)
		}
		if got := f.decided(t, run, RunRequest{Tool: "bots.delegate"}); got.Decision != agentrules.DecidedAsk {
			t.Fatalf("%s bots.delegate after web taint = %q, want ask", run.ID, got.Decision)
		}
	}
}
