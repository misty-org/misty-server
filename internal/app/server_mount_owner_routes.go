package app

import api "github.com/misty-org/misty-server/internal/platform/httpapi"

func (s *Server) mountOwnerRoutes(prefix string) {
	s.mountAgentControlRoutes(prefix)
	s.mountMemoryRoutes(prefix)
	s.mountRunRoutes(prefix)
	s.mountSharedWorkspaceRoutes(prefix)

	s.Router.Get(prefix+"/me/workspaces/{workspaceID}/threads", api.ListOwnerWorkspaceThreads(s.Database))
	s.Router.Put(prefix+"/me/workspaces/{workspaceID}/threads", api.PutOwnerWorkspaceThread(s.Database))
	s.Router.Delete(prefix+"/me/workspaces/{workspaceID}/threads/{threadID}", api.DeleteOwnerWorkspaceThread(s.Database))

	// Synced Build thread index for reading offline hosts' threads (TEAM-27).
	s.Router.Get(prefix+"/me/build-threads", api.ListOwnerBuildThreads(s.Database))
	s.Router.Put(prefix+"/me/build-threads", api.PutOwnerBuildThread(s.Database))
	s.Router.Delete(prefix+"/me/build-threads", api.DeleteOwnerBuildThread(s.Database))
	s.Router.Delete(prefix+"/me/build-threads/{threadID}", api.DeleteOwnerBuildThread(s.Database))

	// Cross-computer owner agent-to-agent message relay (TEAM-34).
	s.Router.Post(prefix+"/me/agent-messages", api.SendOwnerAgentMessage(s.Database))
	s.Router.Get(prefix+"/me/agent-messages", api.ListOwnerAgentMessages(s.Database))
	s.Router.Post(prefix+"/me/agent-messages/{id}/reply", api.ReplyOwnerAgentMessage(s.Database))

	// Per-host notification severity preferences (TEAM-41, TEAM-43).
	s.Router.Get(prefix+"/me/notification-preferences", api.GetOwnerNotificationPreferences(s.Database))
	s.Router.Put(prefix+"/me/notification-preferences", api.PutOwnerNotificationPreference(s.Database))
	s.Router.Delete(prefix+"/me/notification-preferences", api.DeleteOwnerNotificationPreference(s.Database))

	s.Router.Get(prefix+"/me/agent-sessions", api.ListOwnerAgentSessions(s.Database))
	s.Router.Put(prefix+"/me/agent-sessions", api.PutOwnerAgentSession(s.Database))
	s.Router.Delete(prefix+"/me/agent-sessions/{sessionID}", api.DeleteOwnerAgentSession(s.Database))
	s.Router.Get(prefix+"/me/agent-sessions/{sessionID}/turns", api.ListOwnerAgentTurns(s.Database))
	s.Router.Put(prefix+"/me/agent-sessions/{sessionID}/turns", api.PutOwnerAgentTurns(s.Database))

	// Read-only Build chat sharing (TEAM-05): owner management & separate viewer read-only routes.
	s.Router.Get(prefix+"/me/build-chats/{sessionID}/share", api.GetBuildChatShare(s.Database))
	s.Router.Put(prefix+"/me/build-chats/{sessionID}/share", api.PutBuildChatShare(s.Database))
	s.Router.Delete(prefix+"/me/build-chats/{sessionID}/share", api.DeleteBuildChatShare(s.Database))
	s.Router.Get(prefix+"/me/shared-build-chats", api.ListSharedBuildChats(s.Database))
	s.Router.Get(prefix+"/me/shared-build-chats/{sessionID}/turns", api.ListSharedBuildChatTurns(s.Database))
	// Working in a chat that runs on a computer of its own: what the chosen people do, and the owner's computer's side.
	s.Router.Get(prefix+"/me/shared-build-chats/{sessionID}/together", api.SharedBuildChatTogether(s.Database))
	s.Router.Post(prefix+"/me/shared-build-chats/{sessionID}/here", api.HereInSharedBuildChat(s.Database))
	s.Router.Post(prefix+"/me/shared-build-chats/{sessionID}/actions", api.ActInSharedBuildChat(s.Database))
	s.Router.Post(prefix+"/me/shared-build-chats/{sessionID}/preview", api.AskSharedBuildChatPreview(s.Database, s.Realtime))
	s.Router.Post(prefix+"/me/build-chats/{sessionID}/hand-over", api.HandOverSharedBuildChat(s.Database))
	s.Router.Put(prefix+"/me/build-chats/{sessionID}/machine", api.PutSharedBuildChatMachine(s.Database))
	s.Router.Put(prefix+"/me/build-chats/{sessionID}/live", api.PutSharedBuildChatLive(s.Database))
	s.Router.Get(prefix+"/me/build-chat-actions", api.ListSharedBuildChatActions(s.Database))
	s.Router.Post(prefix+"/me/build-chats/{sessionID}/actions/{actionID}/finish", api.FinishSharedBuildChatAction(s.Database))

	s.Router.Get(prefix+"/me/queued-messages", api.ListQueuedMessages(s.Database))
	s.Router.Post(prefix+"/me/queued-messages", api.SendQueuedMessage(s.Database, s.Realtime))
	s.Router.Put(prefix+"/me/queued-messages/order", api.OrderQueuedMessages(s.Database))
	s.Router.Delete(prefix+"/me/queued-messages/{messageID}", api.CancelQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/take", api.TakeQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/finish", api.FinishQueuedMessage(s.Database))
	s.Router.Get(prefix+"/me/queued-attachments/{attachmentID}", api.GetQueuedAttachment(s.Database))
	s.Router.Put(prefix+"/me/queued-attachments/{attachmentID}", api.PutQueuedAttachment(s.Database))

	s.Router.Post(prefix+"/me/computers/{deviceID}/requests", api.AskComputer(s.Database, s.Realtime))

	s.Router.Get(prefix+"/me/bots", api.ListOwnerBots(s.Database))
	s.Router.Put(prefix+"/me/bots", api.PutOwnerBot(s.Database))
	s.Router.Get(prefix+"/me/bot-conversations", api.ListBotConversations(s.Database))
	s.Router.Post(prefix+"/me/bot-conversations", api.StartBotConversation(s.Database))
	s.Router.Patch(prefix+"/me/bot-conversations/{conversationID}", api.ReadBotConversation(s.Database))
	s.Router.Get(prefix+"/me/waiting", api.ListWaiting(s.Database))
	s.Router.Post(prefix+"/me/waiting/{itemID}/seen", api.SeenWaiting(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/mentions", api.ListOwnerBotMentions(s.Database))
	s.Router.Patch(prefix+"/me/bots/{botID}/mentions/{mentionID}", api.UpdateOwnerBotMention(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/mentions/{mentionID}/publish", api.PublishOwnerBotMention(s.Database))
}
