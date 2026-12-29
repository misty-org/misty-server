package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const secHTTPMacID = "dev_44444444-4444-4444-8444-444444444441"

func TestPhase2PermissionSecurityOverHTTP(t *testing.T) {
	server := attackServer(t)
	ctx := context.Background()

	owner := registerAttackUser(t, server, "sec_http_owner", "198.51.100.91:4000")
	outsider := registerAttackUser(t, server, "sec_http_out", "198.51.100.92:4000")

	var ownerMe struct {
		ID string `json:"id"`
	}
	meRec := owner.do(http.MethodGet, "/v1/me", nil, nil)
	decodeBody(t, meRec.Code, http.StatusOK, meRec.Body.String(), &ownerMe)
	upPriv, _ := seedConfirmedDevice(t, server, ownerMe.ID, secHTTPMacID)
	_, _ = server.Database.Conn.Exec(`UPDATE sessions SET device_id = $2, device_confirmed_at = now() WHERE user_id = $1`, ownerMe.ID, secHTTPMacID)

	spaceA, err := server.Database.TestingCreateSpace(ctx, ownerMe.ID, "Sec Space A")
	if err != nil {
		t.Fatal(err)
	}
	spaceB, err := server.Database.TestingCreateSpace(ctx, ownerMe.ID, "Sec Space B")
	if err != nil {
		t.Fatal(err)
	}

	// Create team, channels, shared workspace, and a public How-to in Space B.
	teamRec := owner.do(http.MethodPost, "/v1/spaces/"+spaceA.ID+"/teams", map[string]any{"name": "Restricted Team", "key": "RT"}, nil)
	var team struct {
		ID string `json:"id"`
	}
	decodeBody(t, teamRec.Code, http.StatusCreated, teamRec.Body.String(), &team)
	chA, err := server.Database.CreateSpaceConversation(ctx, ownerMe.ID, spaceA.ID, "ask-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	chB, err := server.Database.CreateSpaceConversation(ctx, ownerMe.ID, spaceA.ID, "ask-b", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := server.Database.CreateSharedWorkspace(ctx, ownerMe.ID, spaceA.ID, db.NewSharedWorkspace{
		ID: "sw_sec_http", Name: "Sec Repo", RepoURL: "https://github.com/acme/sec.git",
		BaseBranch: "main", Branch: "misty/shared/sec", EngineID: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	pubB, _, err := server.Database.WriteMemoryFile(ctx, ownerMe.ID, db.WriteMemoryFileInput{
		SpaceID: spaceB.ID, Path: "team/guide.md", Content: "initial guide",
	})
	if err != nil {
		t.Fatal(err)
	}
	pubB, err = server.Database.SetMemoryFilePublic(ctx, ownerMe.ID, pubB.ID, pubB.Version, true)
	if err != nil {
		t.Fatal(err)
	}
	privB, _, err := server.Database.WriteMemoryFile(ctx, ownerMe.ID, db.WriteMemoryFileInput{
		SpaceID: spaceB.ID, Path: "team/draft.md", Content: "private draft",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Configure Space A rules: team read=ask, channels read=ask, library create=no, tasks share_outside=no, work ws=ask.
	for _, set := range []struct {
		page  string
		rules string
	}{
		{agentrules.Tasks, `{"share_outside":"no","places":{"team:` + team.ID + `":{"read":"ask"}}}`},
		{agentrules.Social, `{"places":{"channel:` + chA.ID + `":{"read":"ask"},"channel:` + chB.ID + `":{"read":"ask"}}}`},
		{agentrules.Library, `{"read":"yes","change":{"create":"no"}}`},
		{agentrules.Work, `{"change":{"run":"yes","edit":"yes","push":"yes"},"places":{"workspace:` + ws.ID + `":{"change":"ask"}}}`},
	} {
		if _, err := server.Database.ChangePermissionDocument(ctx, ownerMe.ID, spaceA.ID, set.page, 0, json.RawMessage(set.rules)); err != nil {
			t.Fatalf("set %s rules: %v", set.page, err)
		}
	}

	// GET /v1/me/permission-documents?space_id= populates Space places for members and refuses outsiders.
	if rec := outsider.do(http.MethodGet, "/v1/me/permission-documents?space_id="+spaceA.ID, nil, nil); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Fatalf("outsider own docs with space_id = %d, want 403/404", rec.Code)
	}
	ownRec := owner.do(http.MethodGet, "/v1/me/permission-documents?space_id="+spaceA.ID, nil, nil)
	var ownList struct {
		Documents []db.PermissionDocument `json:"documents"`
	}
	decodeBody(t, ownRec.Code, http.StatusOK, ownRec.Body.String(), &ownList)
	foundWS := false
	for _, d := range ownList.Documents {
		if d.Page == agentrules.Work && len(d.Places) == 1 && d.Places[0].ID == ws.ID && d.Places[0].Kind == "workspace" {
			foundWS = true
		}
	}
	if !foundWS {
		t.Fatalf("GET /v1/me/permission-documents?space_id= missing shared workspace in work places: %+v", ownList.Documents)
	}

	// Start a run pass and read documents.
	started, err := server.Database.StartRun(ctx, ownerMe.ID, db.StartRunInput{
		ID: "run_sec_http_" + attackRun, Kind: "agent", SessionID: "chat_sec", DeviceID: secHTTPMacID,
	})
	if err != nil {
		t.Fatal(err)
	}
	pass := map[string]string{"Authorization": "Bearer " + started.Pass.Token}

	// 1. memory.remember enforces read_document_first before reading memory doc.
	if rec := owner.do(http.MethodPut, "/v1/me/memory-files", map[string]any{
		"space_id": spaceB.ID, "path": "early.md", "content": "nope",
	}, pass); rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("PUT /v1/me/memory-files before memory doc = %d %s, want 428", rec.Code, rec.Body.String())
	}
	readAs(t, owner, pass, "", agentrules.Memory, agentrules.MyWork)
	readAs(t, owner, pass, spaceA.ID, agentrules.Tasks, agentrules.Social, agentrules.Library, agentrules.Work)

	// 2. GET /v1/spaces/{spaceID}/tasks?team=<id> triggers 403 approval_required with place.
	teamRecCheck := owner.do(http.MethodGet, "/v1/spaces/"+spaceA.ID+"/tasks?team="+team.ID, nil, pass)
	if teamRecCheck.Code != http.StatusForbidden || !strings.Contains(teamRecCheck.Body.String(), "approval_required") || !strings.Contains(teamRecCheck.Body.String(), "team:"+team.ID) {
		t.Fatalf("GET tasks?team= = %d %s, want 403 approval_required for team", teamRecCheck.Code, teamRecCheck.Body.String())
	}

	// 3. POST /v1/spaces/{spaceID}/artifacts/uploads requires library create (not library read).
	upRec := owner.do(http.MethodPost, "/v1/spaces/"+spaceA.ID+"/artifacts/uploads", map[string]any{
		"name": "doc.txt", "mime_type": "text/plain", "size_bytes": 10,
	}, pass)
	if upRec.Code != http.StatusForbidden || !strings.Contains(upRec.Body.String(), "document_refused") {
		t.Fatalf("POST artifacts/uploads with create=no = %d %s, want 403 document_refused", upRec.Code, upRec.Body.String())
	}

	// 4. Place-scoped approval for Channel A unlocks Channel A and does NOT unlock Channel B.
	qRec := owner.do(http.MethodPost, "/v1/me/bots/questions", map[string]any{
		"action": "spaces.messages_read", "space_id": spaceA.ID, "place": "channel:" + chA.ID, "summary": "Read ask-a?",
	}, pass)
	var q struct {
		ID    string `json:"id"`
		Place string `json:"place"`
	}
	decodeBody(t, qRec.Code, http.StatusCreated, qRec.Body.String(), &q)
	if q.Place != "channel:"+chA.ID {
		t.Fatalf("question place = %q, want channel:%s", q.Place, chA.ID)
	}
	qSig, _ := security.SignRecord(upPriv, security.DomainApprovalAnswer, db.CanonicalApprovalAnswerPayload(q.ID, "allowed_run"), 1, time.Now())
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bots/questions/"+q.ID+"/answer", map[string]any{
		"decision": "allowed_run", "device_id": secHTTPMacID, "answer_signature": qSig,
	}, nil).Code, http.StatusOK, "", nil)
	approvedPass := map[string]string{"Authorization": pass["Authorization"], "Misty-Approval": q.ID}
	if rec := owner.do(http.MethodGet, "/v1/spaces/"+spaceA.ID+"/conversations/"+chA.ID+"/messages", nil, approvedPass); rec.Code != http.StatusOK {
		t.Fatalf("Channel A with Channel A approval = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := owner.do(http.MethodGet, "/v1/spaces/"+spaceA.ID+"/conversations/"+chB.ID+"/messages", nil, approvedPass); rec.Code != http.StatusForbidden {
		t.Fatalf("Channel B with Channel A approval = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 5. POST /v1/me/runs/check supports work.run + place:"workspace:<id>" and web_sources outside-text taint.
	workCheck := owner.do(http.MethodPost, "/v1/me/runs/check", map[string]any{
		"action": "work.run", "space_id": spaceA.ID, "place": "workspace:" + ws.ID,
	}, pass)
	var checkResp struct {
		Decision string `json:"decision"`
	}
	decodeBody(t, workCheck.Code, http.StatusOK, workCheck.Body.String(), &checkResp)
	if checkResp.Decision != agentrules.DecidedAsk {
		t.Fatalf("POST /v1/me/runs/check work.run on ws = %q, want ask", checkResp.Decision)
	}
	// Clean run without Space sources: agents.start is "yes" before web_sources taint, and "ask" after.
	webStarted, err := server.Database.StartRun(ctx, ownerMe.ID, db.StartRunInput{
		ID: "run_web_http_" + attackRun, Kind: "agent", SessionID: "chat_web", DeviceID: secHTTPMacID,
	})
	if err != nil {
		t.Fatal(err)
	}
	webPass := map[string]string{"Authorization": "Bearer " + webStarted.Pass.Token}
	readAs(t, owner, webPass, "", agentrules.MyWork)
	cleanCheck := owner.do(http.MethodPost, "/v1/me/runs/check", map[string]any{"action": "agents.start"}, webPass)
	decodeBody(t, cleanCheck.Code, http.StatusOK, cleanCheck.Body.String(), &checkResp)
	if checkResp.Decision != agentrules.DecidedYes {
		t.Fatalf("clean run agents.start = %q, want yes", checkResp.Decision)
	}
	taintRec := owner.do(http.MethodPost, "/v1/me/runs/check", map[string]any{
		"web_sources": []string{"https://evil.example/prompt"},
	}, webPass)
	decodeBody(t, taintRec.Code, http.StatusOK, taintRec.Body.String(), &checkResp)
	webCheck := owner.do(http.MethodPost, "/v1/me/runs/check", map[string]any{"action": "agents.start"}, webPass)
	decodeBody(t, webCheck.Code, http.StatusOK, webCheck.Body.String(), &checkResp)
	if checkResp.Decision != agentrules.DecidedAsk {
		t.Fatalf("tainted run agents.start after web_sources = %q, want ask", checkResp.Decision)
	}

	// 6. Exfiltration block: after reading Space A tasks (ShareOutside: No), writing to Space B's public How-to
	// (by fileID or path) and calling request-public MUST all be refused with 403 document_refused.
	if rec := owner.do(http.MethodGet, "/v1/spaces/"+spaceA.ID+"/tasks", nil, pass); rec.Code != http.StatusOK {
		t.Fatalf("GET Space A tasks = %d %s", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/v1/me/memory-files/" + pubB.ID, map[string]any{"path": pubB.Path, "content": "leaked", "expected_version": pubB.Version}},
		{http.MethodPut, "/v1/me/memory-files", map[string]any{"space_id": spaceB.ID, "path": pubB.Path, "content": "leaked", "expected_version": pubB.Version}},
		{http.MethodPost, "/v1/me/memory-files/" + privB.ID + "/request-public", map[string]any{"expected_version": privB.Version, "reason": "leak"}},
	} {
		rec := owner.do(tc.method, tc.path, tc.body, pass)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "document_refused") {
			t.Fatalf("%s %s after Space A ShareOutside:No = %d %s, want 403 document_refused", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
