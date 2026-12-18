package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAnAgentRepliesForTheMemberWhoseMentionAskedIt(t *testing.T) {
	f := newAgentFixture(t, "agent-replies")
	mention := []MessageSpan{{Type: "text", Text: "look into this "}, {Type: "mention", AgentID: threadAgentID, Label: "Scout"}}
	askedByOther, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.rest.ID, f.space.ID, mention, nil, nil, "", "")
	if err != nil {
		t.Fatalf("mentioning a teammate's agent, outside its Project: %v", err)
	}
	reply := func(userID, replyTo string) (*SpaceMessage, error) {
		return f.database.CreateAgentReply(f.ctx, userID, f.space.ID, "", AgentReplyInput{
			AgentID: threadAgentID, ReplyToMessageID: replyTo, Content: plainSpans("Found it."),
			Steps: []string{"Read plan.md", " "}, Model: "sonnet",
		})
	}
	if _, err := reply(f.crew.ID, askedByOther.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone else answering for the writer's mention = %v", err)
	}
	// Owner-only invocation: a non-owner cannot run another member's agent even when mentioning it.
	if _, err := reply(f.rest.ID, askedByOther.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a non-owner running someone else's agent = %v", err)
	}
	agents, err := f.database.SpaceAgents(f.ctx, f.crew.ID, f.space.ID)
	var project string
	for _, a := range agents {
		if a.AgentID == threadAgentID {
			project = a.ProjectID
		}
	}
	if err != nil || project == "" {
		t.Fatalf("the crew's agent = %+v, %v", agents, err)
	}
	if _, err := f.database.AddProjectMember(f.ctx, f.crew.ID, f.space.ID, project, f.rest.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := reply(f.rest.ID, askedByOther.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a non-owner in the agent's Project running someone else's agent = %v", err)
	}

	asked, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, mention, nil, nil, "", "")
	if err != nil {
		t.Fatalf("owner mentioning their own agent: %v", err)
	}
	plain, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, plainSpans("no one asked"), nil, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reply(f.crew.ID, plain.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("an agent answering a message that never named it = %v", err)
	}
	answered, err := reply(f.crew.ID, asked.ID)
	if err != nil {
		t.Fatalf("the owner's agent reply = %v", err)
	}
	if answered.SenderKind != "agent" || answered.Sender.AgentID != threadAgentID || answered.Sender.RunByUserID != f.crew.ID ||
		answered.Agent == nil || answered.Agent.Name != "Scout" || len(answered.Agent.Steps) != 1 || answered.Agent.Model != "sonnet" ||
		answered.ReplyToMessageID != asked.ID {
		t.Fatalf("agent reply = %#v", answered)
	}

	chained := answered
	for depth := 1; depth < 4; depth++ {
		next, err := f.database.CreateAgentReply(f.ctx, f.crew.ID, f.space.ID, "", AgentReplyInput{
			AgentID: threadAgentID, ReplyToMessageID: chained.ID,
			Content: []MessageSpan{{Type: "mention", AgentID: threadAgentID, Label: "Scout"}, {Type: "text", Text: " again"}},
		})
		if depth == 1 && !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("an agent answering a reply that names no agent = %v", err)
		}
		if err != nil {
			break
		}
		chained = next
	}

	if err := f.database.RemoveSpaceAgent(f.ctx, f.owner.ID, f.space.ID, threadAgentID); err != nil {
		t.Fatal(err)
	}
	messages, err := f.database.SpaceMessages(f.ctx, f.owner.ID, f.space.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, message := range messages {
		kept = kept || message.ID == answered.ID && message.Agent != nil && message.Agent.Name == "Scout" && message.SenderName == "Scout"
	}
	if !kept {
		t.Fatal("a gone agent's reply lost its name")
	}
	if _, err := reply(f.crew.ID, asked.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a gone agent answering = %v", err)
	}
}
