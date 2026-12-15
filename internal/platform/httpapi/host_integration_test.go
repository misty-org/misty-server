package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// scripts/test-background-host.sh creates a disposable Postgres instance and
// builds the exact ignored Rust fixture before running this local contract.
func TestBackgroundHostContract(t *testing.T) {
	binary := os.Getenv("MISTY_TEST_HOST_BIN")
	if binary == "" {
		t.Skip("run scripts/test-background-host.sh with the sibling misty checkout")
	}
	f := backgroundFixture{spaceRouteFixture: newSpaceRouteFixture(t)}
	ctx := t.Context()
	user, space := f.owner, f.space.ID
	channels, err := f.database.SpaceConversations(ctx, user, space)
	if err != nil || len(channels) == 0 {
		t.Fatalf("main channel: %v", err)
	}
	channel := channels[0].ID
	threads, err := f.database.AgentThreads(ctx, user, space, channel)
	if err != nil || len(threads) == 0 {
		t.Fatalf("main thread: %v", err)
	}
	thread := threads[0].ID
	rt := NewRealtimeService(f.database, f.database.DSN)
	if err = rt.Start(); err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	t.Setenv("MISTY_AGENT_MENTIONS", "1")
	store := NewMemoryLibraryObjectStore()
	service := NewAgentThreadService(f.database, rt, store)
	spaces := &SpacesService{database: f.database}
	f.mountBackgroundRoutes(service, spaces)
	path := "/spaces/" + space + "/conversations/" + channel + "/agent-threads/" + thread
	server := httptest.NewServer(f.router)
	defer server.Close()
	f.base = server.URL
	if _, err = f.database.HelloAccountDevice(ctx, user, "", db.AccountDevice{ID: hostTestLaptop, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	laptop := testkit.NewDeviceSession(t, f.database, f.owner, "Studio", hostTestLaptop)
	stop := f.startHost(binary, laptop)
	defer stop()
	wait := func(label string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", label)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	wait("signed-in background host", func() bool {
		devices, err := f.database.ChannelDevices(ctx, user, space, channel)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range devices.Devices {
			if d.ID == hostTestLaptop && d.Ready {
				return true
			}
		}
		return false
	})
	phone := f.phone()
	ticket := f.request(phone, "POST", "/realtime/tickets", map[string]any{}, 201)["ticket"].(string)
	headers := http.Header{}
	headers.Set("DPoP", phone.Key.ProofFor("GET", f.base+"/realtime", ""))
	socket, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.base, "http")+"/realtime?live=1&ticket="+ticket, headers)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	if err = socket.SetReadDeadline(time.Now().Add(25 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var frame map[string]any
	if err = socket.ReadJSON(&frame); err != nil || frame["type"] != "replay" {
		t.Fatalf("missing phone replay: %v", err)
	}
	sent := f.request(phone, "POST", path+"/messages", map[string]any{"host_only": true, "target_device_id": hostTestLaptop, "client_nonce": "msg_phone", "body": map[string]any{"v": 1, "text": "Check files"}}, 202)
	if sent["lease"] != false {
		t.Fatal("phone unexpectedly received lease")
	}
	read := func() []any { return f.request(phone, "GET", path+"/messages", nil, 200)["messages"].([]any) }
	var decision map[string]any
	wait("server approval checkpoint", func() bool {
		for _, row := range read() {
			m := row.(map[string]any)
			if m["kind"] != "agent" {
				continue
			}
			body := m["body"].(map[string]any)
			if body["done"] == true {
				t.Fatalf("turn ended before approval: %v", body["message"])
			}
			for _, item := range body["items"].([]any) {
				ask := item.(map[string]any)
				if ask["type"] == "approval_request" && ask["status"] == "waiting" {
					action, ok := ask["action"].(map[string]any)
					if !ok || action["type"] != "command" || action["command"] != "echo hi" {
						t.Fatalf("missing action evidence: %v", action)
					}
					decision = map[string]any{"type": "agent_answer", "invocation_id": body["invocationId"], "thread_id": thread, "request_id": ask["requestId"], "decision": map[string]string{"decision": "allow_once"}}
					return true
				}
			}
		}
		return false
	})
	if err = socket.WriteJSON(decision); err != nil {
		t.Fatal(err)
	}
	delivered, streamed := false, false
	for !delivered || !streamed {
		frame = nil
		if err = socket.ReadJSON(&frame); err != nil {
			t.Fatalf("delivery %v, stream %v: %v", delivered, streamed, err)
		}
		switch frame["type"] {
		case "agent_turn_event":
			streamed = true
		case "agent_answer_status":
			if frame["state"] == "delivered" {
				if deadline, ok := frame["expires_at_ms"].(float64); !ok || deadline <= 0 {
					t.Fatal("missing decision deadline")
				}
				delivered = true
			}
		}
	}
	wait("saved response", func() bool {
		messages := read()
		if len(messages) != 2 {
			return false
		}
		raw, _ := json.Marshal(messages)
		if bytes.Contains(raw, []byte("fixture-private-id")) {
			t.Fatal("provider session ID escaped into server transcript")
		}
		return bytes.Contains(raw, []byte("Approved once")) && bytes.Contains(raw, []byte(`"done":true`))
	})

	// Bind one exact, persisted Space Library version. A change in access
	// must force a new provider session without inheriting workspace tools.
	const doc = "approved-private-document"
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(doc)))
	size := int64(len(doc))
	start, err := f.database.StartArtifactUpload(ctx, user, space, checksum, size, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Put(ctx, start.Upload.ObjectKey, strings.NewReader(doc), LibraryObjectMetadata{SHA256: checksum, ByteSize: size, MIMEType: db.ArtifactBlobMIME}); err != nil {
		t.Fatal(err)
	}
	if err = f.database.MarkArtifactUploadLanded(ctx, user, space, start.Upload.ID); err != nil {
		t.Fatal(err)
	}
	art, err := f.database.CreateArtifact(ctx, db.ArtifactCreateInput{ID: "art_44444444-1234-4321-9012-111111111111", UserID: user, SpaceID: space, ThreadID: thread, Name: "Brief", MIME: "text/plain", UploadID: start.Upload.ID})
	if err != nil {
		t.Fatal(err)
	}
	review := f.request(phone, "GET", path+"/environment", nil, 200)
	env := f.request(phone, "PUT", path+"/environment", map[string]any{"review_digest": review["review_digest"], "revision": 0, "enabled": true, "artifact_id": art.Artifact.ID, "version": 1}, 200)
	if env["state"] != "enforced" {
		t.Fatalf("not enforced: %v", env["state"])
	}
	ask := map[string]any{"host_only": true, "target_device_id": hostTestLaptop, "client_nonce": "msg_document", "body": map[string]any{"v": 1, "text": "Summarize the brief"}}
	f.request(phone, "POST", path+"/messages", ask, 409)
	ask["environment_revision"] = env["revision"]
	f.request(phone, "POST", path+"/messages", ask, 202)
	wait("protected document result", func() bool {
		messages := read()
		if len(messages) != 4 {
			return false
		}
		raw, _ := json.Marshal(messages)
		if bytes.Contains(raw, []byte(doc)) {
			t.Fatal("expanded connector context entered the stored turn")
		}
		return bytes.Contains(raw, []byte("Selected brief summarized"))
	})

	// The same Space agent receives only the mention and the selected text.
	// Its dedicated channel's document grant, native history and tools must
	// not be inherited. The result is an ordinary reply to the anchor.
	general, err := f.database.CreateSpaceChannelInCategory(ctx, user, space, "questions", nil, nil, "text", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{general.ID, ""} {
		post := func(spans ...db.MessageSpan) string {
			m, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx, user, space, source, spans, nil, nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			return m.ID
		}
		post(db.MessageSpan{Type: "text", Text: "unselected-mention-history"})
		chosen := post(db.MessageSpan{Type: "text", Text: "chosen-context"})
		if channels[0].AgentID == nil {
			t.Fatal("missing main agent")
		}
		agent := *channels[0].AgentID
		anchor := post(db.MessageSpan{Type: "mention", AgentID: agent, Label: "main"}, db.MessageSpan{Type: "text", Text: " question-in-channel"})
		root := "/spaces/" + space
		if source != "" {
			root += "/conversations/" + source
		}
		mentionPath := root + "/messages/" + anchor + "/agent-runs"
		mention := f.request(phone, "POST", mentionPath, db.MentionAgentInput{ClientNonce: "mention-phone-" + source, AgentID: agent, TargetDeviceID: hostTestLaptop, SelectedIDs: []string{chosen}}, 202)
		if !strings.HasPrefix(mention["thread_id"].(string), "agent_mention_") {
			t.Fatal("expected isolated mention")
		}
		wait("bounded text-channel reply", func() bool {
			var messages []db.SpaceMessage
			var err error
			if source == "" {
				messages, err = f.database.SpaceMessages(ctx, user, space, 0, 10)
			} else {
				messages, err = f.database.SpaceConversationMessages(ctx, user, space, source, 0, 10)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range messages {
				if row.Agent != nil {
					if row.Agent.AgentID != agent || row.ReplyToMessageID != anchor || len(row.Content) != 1 || row.Content[0].Text != "Text reply" {
						t.Fatal("unexpected text reply")
					}
					return true
				}
			}
			return false
		})
	}
	// Shut down the process, queue while offline, then reconnect a new
	// signed-in process on the selected computer. No Desktop reconnect is
	// allowed to claim a turn. The phone does not resubmit its message.
	stop()
	wait("selected computer offline", func() bool {
		devices, err := f.database.ChannelDevices(ctx, user, space, channel)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range devices.Devices {
			if d.ID == hostTestLaptop {
				return !d.Online
			}
		}
		return false
	})
	personal, err := f.database.SavePersonalAgent(ctx, user, "", db.PersonalAgentInput{Name: "Scout", Engine: "claude", Instructions: "Scout-private-instructions"})
	if err != nil {
		t.Fatal(err)
	}
	privatePath := "/spaces/" + personal.DomainID + "/conversations/" + personal.ID + "/agent-threads/" + personal.ThreadID + "/messages"
	f.request(phone, "POST", privatePath, map[string]any{"host_only": true, "target_device_id": hostTestLaptop, "environment_revision": personal.Revision, "client_nonce": "msg_private", "body": map[string]any{"v": 1, "text": "private-request"}}, 202)
	// This aggregate covers both destinations and never returns a run,
	// person, workspace, device or connector identifier.
	admin := chi.NewRouter()
	admin.Use(RequireOperator("fixture-local"))
	NewOperatorAccounts(f.database, nil).Mount(admin)
	metrics := func(status int, queued int64) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/agent-runs/health", nil)
		if status == 200 {
			req.Header.Set("Authorization", "Bearer fixture-local")
		}
		admin.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("operator health status %d", rec.Code)
		}
		if status != 200 {
			return
		}
		var values map[string]int64
		if err := json.Unmarshal(rec.Body.Bytes(), &values); err != nil || len(values) != 5 || values["queued"] != queued || values["abandoned_leases"] != 0 || values["unconfirmed_24h"] != 0 {
			t.Fatalf("unexpected health counters: %v", values)
		}
	}
	metrics(401, 0)
	metrics(200, 1)
	reconnected := f.startHost(binary, laptop)
	defer reconnected()
	wait("personal response after host restart", func() bool {
		private := f.request(phone, "GET", privatePath, nil, 200)["messages"].([]any)
		if len(private) != 2 {
			return false
		}
		raw, _ := json.Marshal(private)
		return bytes.Contains(raw, []byte("Scout private reply")) && !bytes.Contains(raw, []byte("Scout-private-instructions"))
	})
	metrics(200, 0)
	if messages := read(); len(messages) != 4 {
		t.Fatal("personal turn appeared in Space transcript")
	}
}
