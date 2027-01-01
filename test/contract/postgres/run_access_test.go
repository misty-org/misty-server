package db

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

// signingDevice is a computer the person confirmed, with the key only their fingerprint opens and its ordinary one.
type signingDevice struct {
	id                  string
	present, background *ecdsa.PrivateKey
}

func (f rolesFixture) signingDevice(t *testing.T, of *User, deviceID string) signingDevice {
	t.Helper()
	device := signingDevice{id: deviceID}
	jwks := [2]string{}
	for at, key := range []**ecdsa.PrivateKey{&device.present, &device.background} {
		made, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		jwk, _ := json.Marshal(security.PublicJWK(&made.PublicKey))
		*key, jwks[at] = made, string(jwk)
	}
	if _, err := f.database.Conn.Exec(`INSERT INTO account_devices(user_id,device_id,name,platform,confirmed_at,last_seen_at,
			user_present_jkt,user_present_jwk,background_jkt,background_jwk) VALUES($1,$2,'Mac','macos',now(),now(),$3,$4::jsonb,$5,$6::jsonb)`,
		of.ID, deviceID, security.Thumbprint(&device.present.PublicKey), jwks[0], security.Thumbprint(&device.background.PublicKey), jwks[1]); err != nil {
		t.Fatal(err)
	}
	return device
}

func (f rolesFixture) run(t *testing.T, of *User, id, parentID string, spaceIDs ...string) *OwnerRun {
	t.Helper()
	started, err := f.database.StartRun(f.ctx, of.ID, StartRunInput{ID: id, Kind: "agent", SessionID: "chat_" + id, ParentRunID: parentID, DeviceID: memoryDevice, Given: testkit.GivenIn(spaceIDs)})
	if err != nil {
		t.Fatalf("StartRun(%s) = %v", id, err)
	}
	return started.Run
}

// runForOthers is a run whose chat others write in too.
func (f rolesFixture) runForOthers(t *testing.T, of *User, id string) *OwnerRun {
	t.Helper()
	given := permit.Open()
	given.AskedBy = "others"
	started, err := f.database.StartRun(f.ctx, of.ID, StartRunInput{ID: id, Kind: "agent", SessionID: "chat_" + id, DeviceID: memoryDevice, Given: given})
	if err != nil {
		t.Fatalf("StartRun(%s) = %v", id, err)
	}
	return started.Run
}

func (f rolesFixture) readRules(t *testing.T, run *OwnerRun, spaceID string, pages ...string) {
	t.Helper()
	for _, page := range pages {
		if _, err := f.database.RunPagePermit(f.ctx, run, spaceID, page); err != nil {
			t.Fatalf("RunPagePermit(%s) = %v", page, err)
		}
	}
}

// setRules changes a Space's document. Everything the change leaves out keeps its default.
func (f rolesFixture) setRules(t *testing.T, spaceID, page, rules string) *PagePermit {
	t.Helper()
	docs, err := f.database.PagePermits(f.ctx, f.owner.ID, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(docs, func(doc PagePermit) bool { return doc.Page == page })
	doc, err := f.database.ChangePagePermit(f.ctx, f.owner.ID, spaceID, page, docs[at].Revision, json.RawMessage(rules))
	if err != nil {
		t.Fatalf("ChangePagePermit(%s) = %v", page, err)
	}
	return doc
}

// asRun is what the queries behind an allowed request run with.
func (f rolesFixture) asRun(t *testing.T, run *OwnerRun, request RunRequest) context.Context {
	t.Helper()
	decision, err := f.database.AllowRun(f.ctx, run, request)
	if err != nil || decision.Decision != agentrules.DecidedYes {
		t.Fatalf("AllowRun(%+v) = %+v, %v", request, decision, err)
	}
	return decision.Context(f.ctx)
}

func (f rolesFixture) decided(t *testing.T, run *OwnerRun, request RunRequest) *RunDecision {
	t.Helper()
	decision, err := f.database.AllowRun(f.ctx, run, request)
	if err != nil {
		t.Fatalf("AllowRun(%+v) = %v", request, err)
	}
	return decision
}

func TestListsAndSearchLeaveOutWhatADocumentHoldsBack(t *testing.T) {
	a := newArtifactsFixture(t, "run-places")
	f := a.rolesFixture
	f.confirmDevice(t, f.crew, memoryDevice)
	launch, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "launch", nil)
	if err != nil {
		t.Fatal(err)
	}
	salaries, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "salaries", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.say(t, f.owner, launch.ID, "Acme rocket flies")
	f.say(t, f.owner, salaries.ID, "Acme rocket budget")
	team, err := f.makeTeam(t, f.crew, teamNamed("People"))
	if err != nil {
		t.Fatal(err)
	}
	home, open, kept := f.home(t), "Acme rocket paint", "Acme rocket layoffs"
	f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: &open})
	keptTask := f.task(t, f.crew, SpaceTaskInput{TeamID: &team.ID, Title: &kept})
	openPage, keptPage := a.create(t, f.crew.ID, "Plan", "Fly"), a.create(t, f.crew.ID, "Payroll", "Pay")

	f.setRules(t, f.space.ID, agentrules.Social, `{"places":{"channel:`+salaries.ID+`":{"read":"no"}}}`)
	f.setRules(t, f.space.ID, agentrules.Tasks, `{"places":{"team:`+team.ID+`":{"read":"ask"}}}`)
	f.setRules(t, f.space.ID, agentrules.Library, `{"places":{"page:`+keptPage.ID+`":{"read":"no"}}}`)
	run := f.run(t, f.crew, "run_1", "")
	f.readRules(t, run, f.space.ID, agentrules.Social, agentrules.Tasks, agentrules.Library)

	// Everything is read as the role the server runs with, since the database leaves the owner of its tables alone.
	f.database = openRuntimeRoleDatabase(t, f.database)
	titles := func(ctx context.Context) []string {
		found := []string{}
		channels, err := f.database.SpaceConversations(ctx, f.crew.ID, f.space.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, channel := range channels {
			found = append(found, "channel "+channel.Title)
		}
		messages, err := f.database.SearchSpaceMessages(ctx, f.crew.ID, f.space.ID, "rocket", 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range messages {
			found = append(found, "message "+message.ConversationID)
		}
		teams, err := f.database.SpaceTeams(ctx, f.crew.ID, f.space.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, team := range teams {
			found = append(found, "team "+team.Name)
		}
		tasks, err := f.database.SpaceTasks(ctx, f.crew.ID, f.space.ID, SpaceTaskQuery{})
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks.Tasks {
			found = append(found, "task "+task.Title)
		}
		hits, err := f.database.SearchSpaceTasks(ctx, f.crew.ID, f.space.ID, "", "rocket")
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range hits {
			found = append(found, "found "+hit.Task.Title)
		}
		pages, err := f.database.Artifacts(ctx, f.crew.ID, f.space.ID, ArtifactFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, page := range pages.Artifacts {
			found = append(found, "page "+page.ID)
		}
		return found
	}
	held := []string{"channel salaries", "message " + salaries.ID, "team People", "task " + kept, "found " + kept, "page " + keptPage.ID}
	shown := []string{"channel launch", "message " + launch.ID, "team " + home.Name, "task " + open, "found " + open, "page " + openPage.ID}
	person := titles(f.ctx)
	agent := titles(f.asRun(t, run, RunRequest{Tool: "spaces.messages_search", SpaceID: f.space.ID}))
	for _, title := range slices.Concat(held, shown) {
		if !slices.Contains(person, title) {
			t.Errorf("the person doesn't see %q in %v", title, person)
		}
		if slices.Contains(agent, title) != slices.Contains(shown, title) {
			t.Errorf("the agent and %q: %v", title, agent)
		}
	}

	ctx := f.asRun(t, run, RunRequest{Tool: "library.list", SpaceID: f.space.ID})
	if _, err := f.database.Artifact(ctx, f.crew.ID, f.space.ID, keptPage.ID); err == nil {
		t.Error("an agent opened a page the document holds back")
	}
	if _, err := f.database.SpaceTaskDetail(ctx, f.crew.ID, f.space.ID, keptTask.ID); err == nil {
		t.Error("an agent opened a task the document holds back")
	}
	if _, err := f.database.SpaceConversationMessages(ctx, f.crew.ID, f.space.ID, salaries.ID, 0, 50); err == nil {
		t.Error("an agent read a channel the document holds back")
	}
	if got := f.decided(t, run, RunRequest{Tool: "spaces.messages_read", SpaceID: f.space.ID, Places: map[string][]string{"channel": {salaries.ID}}}); got.Decision != agentrules.DecidedNo {
		t.Errorf("reading the channel by name = %q", got.Decision)
	}
	if got := f.decided(t, run, RunRequest{Tool: "teams.task_get", SpaceID: f.space.ID, Places: map[string][]string{"task": {keptTask.ID}}}); got.Decision != agentrules.DecidedAsk {
		t.Errorf("opening the task by name = %q", got.Decision)
	}
}
