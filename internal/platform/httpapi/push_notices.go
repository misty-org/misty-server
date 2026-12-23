package api

import (
	"context"
	"log"
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

// The phone pushes calls the Space's own chat "everyone", as its mute filter does.
func pushChannel(conversationID string) string {
	if conversationID == "" {
		return "everyone"
	}
	return conversationID
}

// A message or a turn is saved whether or not phones can be told, so these only log what went wrong.
func tellChat(ctx context.Context, database *db.Database, message *db.SpaceMessage) {
	notice, err := push.New(push.Chat, push.Fields{Space: message.SpaceID, Channel: pushChannel(message.ConversationID)})
	if err == nil {
		err = database.QueueChatPush(context.WithoutCancel(ctx), db.ChatPush{SpaceID: message.SpaceID, ConversationID: message.ConversationID,
			SenderID: message.SenderUserID, ThreadRootID: message.ThreadRootID, Content: message.Content}, notice)
	}
	if err != nil {
		log.Printf("queue chat push: %v", err)
	}
}

func tellAgents(ctx context.Context, database *db.Database, userID string, needsYou bool) {
	notice, err := push.New(push.Agents, push.Fields{})
	if err == nil {
		err = database.QueueAgentsPush(context.WithoutCancel(ctx), userID, needsYou, notice)
	}
	if err != nil {
		log.Printf("queue agents push: %v", err)
	}
}

func clearChat(r *http.Request, database *db.Database, userID, spaceID, conversationID string) {
	place := push.Fields{Space: spaceID, Channel: pushChannel(conversationID)}
	chat, err := push.New(push.Chat, place)
	if err != nil {
		return
	}
	read, err := push.New(push.Read, place)
	if err == nil {
		err = database.ClearChatPush(context.WithoutCancel(r.Context()), userID, currentSessionHash(r), chat.PushCollapse(), read)
	}
	if err != nil {
		log.Printf("clear chat push: %v", err)
	}
}
