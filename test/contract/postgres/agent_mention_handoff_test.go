package db

import (
	"encoding/json"
	"errors"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"strings"
	"testing"
)

func TestAgentMentionBoundedHostAndReviewedHandoff(t *testing.T) {
	t.Setenv("MISTY_AGENT_MENTIONS", "1")
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "")
	f := newAgentThreadFixture(t)
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	db, ctx, space, actor, admin := f.database, f.ctx, f.space.ID, f.bob.ID, f.alice.ID
	general, err := db.CreateSpaceChannelInCategory(ctx, admin, space, "questions", nil, nil, "text", "", "")
	if err != nil {
		t.Fatal(err)
	}
	channel := general.ID
	post := func(sender string, content []MessageSpan) string {
		msg, _, err := db.CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx, sender, space, channel, content, nil, nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return msg.ID
	}
	device := "dev_0b6f4f3e-8a35-4c55-9a62-5c8b7e2a1d90"
	if _, err = db.HelloAccountDevice(ctx, actor, "", AccountDevice{ID: device, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.SetDeviceRemoteControl(ctx, actor, device, true); err != nil {
		t.Fatal(err)
	}
	if _, err = db.EnterDevicePresence(ctx, actor, device, "i.host", PresenceHost); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetDeviceReadiness(ctx, "i.host", actor, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	conns := fakeAgentConnections{"i.host": actor}
	skip := post(actor, plainSpans("unrelated history"))
	quote := post(admin, plainSpans("specific details"))
	spans := []MessageSpan{{Type: "mention", AgentID: bobAgentID, Label: "Scout"}, {Type: "text", Text: " please summarize"}}
	wanted := post(actor, spans)
	input := MentionAgentInput{AgentID: bobAgentID, TargetDeviceID: device, ClientNonce: "q", SelectedIDs: []string{quote}}
	mention := func(user, anchor string) (MentionAgentRun, error) {
		return db.MentionAgent(ctx, user, space, channel, anchor, input, conns)
	}
	if _, err = mention(admin, wanted); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("admin run for someone else: %v", err)
	}
	if _, err = mention(actor, skip); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("unmentioned: %v", err)
	}
	if _, err = db.CreateAgentReply(ctx, actor, space, channel, AgentReplyInput{AgentID: bobAgentID, ReplyToMessageID: wanted, Content: plainSpans("fake")}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("legacy spoof: %v", err)
	}
	blank := post(actor, []MessageSpan{{Type: "mention", AgentID: bobAgentID}, {Type: "text", Text: "unlabelled"}})
	if _, err = mention(actor, blank); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("unlabelled mention %v", err)
	}
	run, err := mention(actor, wanted)
	if err != nil || run.Queued == nil {
		t.Fatalf("queue %+v: %v", run, err)
	}
	if retry, err := mention(actor, wanted); err != nil || retry.Queued == nil || retry.Queued.ID != run.Queued.ID {
		t.Fatalf("duplicate: %+v %v", retry, err)
	}
	if _, err = db.EditAgentQueueEntry(ctx, actor, space, channel, run.ThreadID, run.Queued.ID, bodyFor("new text")); err == nil {
		t.Fatal("edited anchor")
	}
	if _, err = db.SendAgentThreadMessage(ctx, actor, space, channel, run.ThreadID, AgentSend{Body: bodyFor("new text"), ClientNonce: "other", EnvironmentRevision: 1, HostOnly: true, Target: device}, conns); err == nil {
		t.Fatal("queued second prompt")
	}
	claim := func(r MentionAgentRun) AgentSent {
		out, err := db.ClaimAgentQueueEntry(ctx, actor, space, channel, r.ThreadID, r.Queued.ID, AgentClaim{ConnectionID: "i.host", DeviceID: device, EnvironmentSchema: 1}, conns)
		if err != nil || !out.Lease || out.EnvironmentSchema != 1 {
			t.Fatalf("claim %+v: %v", out, err)
		}
		return out
	}
	sent := claim(run)
	if _, _, err := db.ControlAgentRun(ctx, actor, run.ThreadID, sent.Message.ID, false); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("hidden steer: %v", err)
	}
	if _, _, err := db.PostAgentTurn(ctx, actor, space, channel, run.ThreadID, AgentTurn{ReplyTo: sent.Message.ID, ConnectionID: "i.host", TurnNonce: "ask", Body: json.RawMessage(`{"v":2,"invocationId":"x","items":[{"type":"approval_request","requestId":"danger","status":"waiting"}]}`)}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("tool request: %v", err)
	}
	body := string(sent.Message.Body)
	if !strings.Contains(body, "specific details") || !strings.Contains(body, "please summarize") || strings.Contains(body, "unrelated history") {
		t.Fatalf("wrong prompt: %v", body)
	}
	snapshot, err := db.ResolveThreadEnvironment(ctx, actor, space, channel, run.ThreadID, AgentEnvironmentRequest{Scope: sent.SessionScope, ConnectionID: "i.host", DeviceID: device, MessageID: sent.Message.ID})
	if err != nil || len(snapshot.Bindings)+len(snapshot.Skills) != 0 || snapshot.Document != nil || snapshot.OutputScope != "thread" {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	finish := func(r MentionAgentRun, s AgentSent) error {
		_, _, err := db.PostAgentTurn(ctx, actor, space, channel, r.ThreadID, AgentTurn{ReplyTo: s.Message.ID, ConnectionID: "i.host", TurnNonce: "t", Done: true, Body: json.RawMessage(`{"v":2,"done":true,"message":{"state":"completed","content":"short answer"},"items":[{"content":"hidden"}]}`)})
		return err
	}
	if err = finish(run, sent); err != nil {
		t.Fatal(err)
	}
	if err = finish(run, sent); err != nil {
		t.Fatal(err)
	}
	messages, err := db.SpaceConversationMessages(ctx, admin, space, channel, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range messages {
		if m.Agent != nil {
			n++
			if m.Agent.AgentID != bobAgentID || m.ReplyToMessageID != wanted || m.Content[0].Text != "short answer" {
				t.Fatalf("reply %+v", m)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d replies", n)
	}

	yes := true
	if _, err = db.ThreadEnvironment(ctx, admin, space, f.channel.ID, f.main.ID, &AgentEnvironmentChange{Enabled: &yes}); err != nil {
		t.Fatal(err)
	}
	dest, err := db.AgentDestinations(ctx, actor, space, channel, "")
	if err != nil || len(dest) != 1 || dest[0].ThreadID != f.main.ID {
		t.Fatalf("destinations %+v %v", dest, err)
	}
	h := AgentHandoffInput{SourceConversationID: channel, SelectedIDs: []string{quote}, Prompt: "Use this", EnvironmentRevision: 1, TargetDeviceID: device, ClientNonce: "forward"}
	handoff := func() (AgentHandoffResult, error) {
		return db.HandoffAgent(ctx, actor, space, f.channel.ID, f.main.ID, h, conns)
	}
	preview, err := handoff()
	if err != nil || preview.Confirmation == "" || !strings.Contains(preview.Text, "specific details") || strings.Contains(preview.Text, "unrelated history") {
		t.Fatalf("preview %+v %v", preview, err)
	}
	h.Reviewed = true
	if _, err = handoff(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("no preview token: %v", err)
	}
	h.Confirmation = preview.Confirmation
	h.SelectedIDs = []string{skip}
	if _, err = handoff(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("swapped message: %v", err)
	}
	h.SelectedIDs = []string{quote}
	actual, err := handoff()
	if err != nil || actual.Queued == nil || !strings.Contains(string(actual.Queued.Body), "specific details") {
		t.Fatalf("handoff %+v: %v", actual, err)
	}
	// General is represented by a NULL conversation on both the input and
	// final reply. No conversation or inherited history is created.
	normalChannel := channel
	normalInput := input
	channel = ""
	input.ClientNonce = "general"
	generalAnchor := post(actor, spans)
	if _, err := mention(actor, generalAnchor); err == nil {
		t.Fatal("general inherited selected text from another channel")
	}
	input.SelectedIDs = nil
	generalRun, err := mention(actor, generalAnchor)
	if err != nil {
		t.Fatal(err)
	}
	if ds, err := db.AgentDestinations(ctx, actor, space, "", ""); err != nil || len(ds) != 1 {
		t.Fatalf("general targets %+v %v", ds, err)
	}
	channel = "general_" + space
	generalClaim := claim(generalRun)
	if err = finish(generalRun, generalClaim); err != nil {
		t.Fatal(err)
	}
	generalMessages, err := db.SpaceMessages(ctx, admin, space, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range generalMessages {
		found = found || m.ConversationID == "" && m.ReplyToMessageID == generalAnchor && m.Agent != nil
	}
	if !found {
		t.Fatal("missing general reply")
	}
	channel = normalChannel
	input = normalInput
	input.ClientNonce = "retry2"
	second, err := mention(actor, post(actor, spans))
	if err != nil {
		t.Fatal(err)
	}
	secondSent := claim(second)
	if _, err = db.UpdateSpaceConversationMessage(ctx, admin, space, channel, quote, plainSpans("edited after consent"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err = handoff(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("edited after review: %v", err)
	}
	if err = finish(second, secondSent); err == nil {
		t.Fatal("published after edited context")
	}
	input.ClientNonce = "retry3"
	third, err := mention(actor, post(actor, spans))
	if err != nil {
		t.Fatal(err)
	}
	thirdSent := claim(third)
	if err = db.LeaveSpace(ctx, f.carol.ID, space); err != nil {
		t.Fatal(err)
	}
	if err = finish(third, thirdSent); err == nil {
		t.Fatal("published after audience change")
	}
}
