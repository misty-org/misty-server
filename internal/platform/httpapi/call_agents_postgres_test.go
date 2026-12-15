package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestVoiceAgentConsentAndAddress(t *testing.T) {
	f := newSpaceRouteFixture(t)
	ctx := t.Context()
	t.Setenv("MISTY_CALL_AGENTS", "1")
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	user, space := f.owner, f.space.ID
	channels, err := f.database.SpaceConversations(ctx, user, space)
	if err != nil || len(channels) == 0 {
		t.Fatal(err)
	}
	channel := channels[0].ID
	threads, err := f.database.AgentThreads(ctx, user, space, channel)
	if err != nil || len(threads) == 0 {
		t.Fatal(err)
	}
	thread := threads[0].ID
	yes := true
	env, err := f.database.ThreadEnvironment(ctx, user, space, channel, thread, &db.AgentEnvironmentChange{Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	voice, err := f.database.CreateSpaceVoiceChannel(ctx, user, space, "Lounge", nil)
	if err != nil {
		t.Fatal(err)
	}
	room := voiceRoom(space, voice.ID)
	var mu sync.Mutex
	participants := []liveKitParticipant{{Identity: user, SID: "owner-1"}, {Identity: f.member, SID: "other-1"}}
	lk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/twirp/livekit.RoomService/ListParticipants" {
			t.Errorf("unexpected LiveKit operation %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"participants": participants})
	}))
	defer lk.Close()
	watcher := newLiveKitRoomWatcher(lk.URL, "misty", "secret")
	session := testkit.NewDeviceSession(t, f.database, user, "Phone", hostTestPhone)
	if _, err = f.database.HelloAccountDevice(ctx, user, "", db.AccountDevice{ID: hostTestLaptop, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.SetDeviceRemoteControl(ctx, user, hostTestLaptop, true); err != nil {
		t.Fatal(err)
	}
	rt := NewRealtimeService(f.database, "")
	host := &RealtimeClient{UserID: user, DeviceID: hostTestLaptop, host: true, eventPrefix: "host.", sessionClient: db.SessionClientHost, presenceRole: db.PresenceHost, Send: make(chan []byte, 64), Done: make(chan struct{})}
	rt.Register(host)
	rt.enterPresence(host)
	defer rt.Unregister(host)
	if _, _, err = f.database.SetDeviceReadiness(ctx, host.ConnectionID, user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	social := NewSocialService(f.database, rt)
	for _, action := range []string{"review", "consent", "address"} {
		f.router.Post("/calls/{room}/agent/"+action, social.CallAgent(watcher, action))
	}
	call := func(actor, action string, input map[string]any, status int) map[string]any {
		t.Helper()
		path := "/calls/" + room + "/agent/" + action
		var h []string
		if actor == user {
			h = []string{"Authorization", "DPoP " + session.Access, "DPoP", session.Key.Proof("POST", path, session.Access)}
		}
		rec := f.do(actor, "POST", path, input, h...)
		if rec.Code != status {
			t.Fatalf("%s returned %d, want %d: %s", action, rec.Code, status, rec.Body.String())
		}
		if status >= 400 {
			return nil
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	selection := map[string]any{"channel": channel}
	call(f.other, "review", selection, 403)
	state := call(user, "review", selection, 200)
	view := state["review"].(map[string]any)
	if view["participants"] != float64(2) || view["can_address"] != true || len(state["devices"].([]any)) != 1 {
		t.Fatalf("review: %v", state)
	}
	consent := map[string]any{"channel": channel, "thread_id": thread, "generation": view["generation"], "revision": env.Revision, "purpose": "notes", "allow": true}
	ask := maps.Clone(consent)
	delete(ask, "allow")
	ask["text"] = "We agreed on green."
	ask["client_nonce"] = "msg_voice"
	ask["target_device_id"] = hostTestLaptop
	call(user, "consent", consent, 200)
	call(user, "address", ask, 403)
	for _, kind := range []string{"capture", "screen"} {
		blocked := maps.Clone(consent)
		blocked["purpose"] = kind
		call(user, "consent", blocked, 400)
	}
	call(f.member, "consent", consent, 200)
	mu.Lock()
	participants[1].SID = "other-2"
	mu.Unlock()
	call(user, "address", ask, 409)
	view = call(user, "review", selection, 200)["review"].(map[string]any)
	if view["consented"] != float64(0) || view["mine"] != false {
		t.Fatal("new roster inherited consent")
	}
	consent["generation"] = view["generation"]
	ask["generation"] = view["generation"]
	call(user, "consent", consent, 200)
	call(f.member, "consent", consent, 200)
	consent["allow"] = false
	call(f.member, "consent", consent, 200)
	call(user, "address", ask, 403)
	consent["allow"] = true
	call(f.member, "consent", consent, 200)
	sent := call(user, "address", ask, 202)
	entry := sent["queued"].(map[string]any)
	if entry["host_only"] != true || entry["target_device_id"] != hostTestLaptop || entry["body"].(map[string]any)["text"] != "Shared call notes\nWe agreed on green." {
		t.Fatal("wrong run")
	}
	call(user, "address", ask, 202)
	ask["client_nonce"] = "msg_more"
	call(user, "address", ask, 403)
	ask["purpose"] = "question"
	ask["text"] = "Suggest an icon"
	call(user, "address", ask, 202)
	if err := f.database.ForgetVoiceRoster(ctx, room); err != nil {
		t.Fatal(err)
	}
	ask["client_nonce"] = "msg_again"
	call(user, "address", ask, 409)
	t.Setenv("MISTY_CALL_AGENTS", "")
	call(user, "review", selection, 404)
}
