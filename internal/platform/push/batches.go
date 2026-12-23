package push

import (
	"context"
	"fmt"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
)

// tell fills in what a batched notice says at this moment. It answers false when there is nothing left to tell, because
// the owner read the chat or answered the agent while the notice waited.
func tell(ctx context.Context, store Store, targetID string, notice Notice) (Notice, bool, error) {
	joining := ""
	switch notice.Code {
	case Chat:
		conversationID := notice.Channel
		if conversationID == "everyone" {
			conversationID = ""
		}
		digest, err := store.ChatPushDigest(ctx, targetID, notice.PushCollapse(), notice.Space, conversationID)
		if err != nil || digest.Messages == 0 {
			return notice, false, err
		}
		notice.Title, notice.Who = clip(chatTitle(digest), titleChars), clip(names(digest.From), whoChars)
		notice.Messages, notice.Mentions, notice.Quiet = digest.Messages, digest.Mentions, digest.Quiet
		joining = notice.PushCollapse()
	case Agents:
		digest, err := store.AgentsPushDigest(ctx, targetID)
		if err != nil || digest.NeedsYou+digest.Finished == 0 {
			return notice, false, err
		}
		notice.NeedsYou, notice.Finished, notice.Quiet = digest.NeedsYou, digest.Finished, digest.Quiet
		if cleanID(digest.Conversation) {
			notice.Conversation = digest.Conversation
		}
		joining = notice.PushCollapse()
	case Read:
	default:
		return notice, true, nil
	}
	badge, err := store.PushBadge(ctx, targetID, joining)
	notice.Badge = badge
	return notice, err == nil, err
}

func (n Notice) batched() bool { return n.Code == Chat || n.Code == Agents }

func chatTitle(chat db.ChatPushDigest) string {
	switch {
	case chat.Audience == db.ChannelAudienceDirect:
		return names(chat.From)
	case chat.Audience == db.ChannelAudienceGroup:
		return chat.Chat
	}
	return "#" + chat.Chat + " · " + chat.Space
}

func names(from []string) string {
	switch len(from) {
	case 0:
		return "Someone"
	case 1:
		return from[0]
	case 2:
		return from[0] + " and " + from[1]
	}
	return fmt.Sprintf("%s, %s and others", from[0], from[1])
}

func chatWords(messages, mentions int, who string) string {
	switch {
	case mentions == 1 && messages == 1:
		return who + " mentioned you"
	case mentions > 0:
		return counted(messages, "new message") + ", " + counted(mentions, "mention")
	case messages == 1:
		return "New message from " + who
	}
	return counted(messages, "new message") + " from " + who
}

// agentWords never says what an agent was asked or did: a lock screen is not private.
func agentWords(needsYou, finished int) (title, body string) {
	switch {
	case needsYou == 1 && finished == 0:
		return "An agent needs you", ""
	case needsYou == 0 && finished == 1:
		return "An agent finished", ""
	}
	parts := []string{}
	if needsYou > 0 {
		verb := "need you"
		if needsYou == 1 {
			verb = "needs you"
		}
		parts = append(parts, fmt.Sprintf("%d %s", needsYou, verb))
	}
	if finished > 0 {
		parts = append(parts, fmt.Sprintf("%d finished", finished))
	}
	return "Your agents", strings.Join(parts, ", ")
}

func counted(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	if count >= db.MaxPushDigestMessages {
		return fmt.Sprintf("%d+ %ss", db.MaxPushDigestMessages-1, noun)
	}
	return fmt.Sprintf("%d %ss", count, noun)
}
