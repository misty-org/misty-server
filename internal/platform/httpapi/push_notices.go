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
	severity := db.NotificationSeverityDone
	if needsYou {
		severity = db.NotificationSeverityNeedsAction
	}
	tellAgentsWithSeverity(ctx, database, userID, "", severity)
}

func tellAgentsWithSeverity(ctx context.Context, database *db.Database, userID, hostDeviceID, severity string) {
	notice, err := push.New(push.Agents, push.Fields{})
	if err == nil {
		err = database.QueueAgentsPushWithSeverity(context.WithoutCancel(ctx), userID, hostDeviceID, severity, notice)
	}
	if err != nil {
		log.Printf("queue agents push: %v", err)
	}
}

// tellTask runs after a task may have been given to someone. The write itself noted whether it was.
func tellTask(ctx context.Context, database *db.Database, actorID string, task *db.SpaceTask) {
	if task.AssigneeUserID == "" || task.AssigneeUserID == actorID {
		return
	}
	notice, err := push.New(push.Tasks, push.Fields{})
	if err == nil {
		err = database.QueueTasksPush(context.WithoutCancel(ctx), task.AssigneeUserID, notice)
	}
	if err != nil {
		log.Printf("queue task push: %v", err)
	}
}

func tellTaskComment(ctx context.Context, database *db.Database, spaceID string, comment *db.SpaceTaskComment) {
	notice, err := push.New(push.Tasks, push.Fields{})
	if err == nil {
		err = database.QueueTaskCommentPush(context.WithoutCancel(ctx), spaceID, comment, notice)
	}
	if err != nil {
		log.Printf("queue task comment push: %v", err)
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
