package app

import api "github.com/misty-org/misty-server/internal/platform/httpapi"

func (s *Server) mountOwnerRoutes(prefix string) {

	s.Router.Get(prefix+"/me/memory", api.ListOwnerMemory(s.Database))
	s.Router.Post(prefix+"/me/memory", api.CreateOwnerMemory(s.Database))
	s.Router.Patch(prefix+"/me/memory/{memoryID}", api.UpdateOwnerMemory(s.Database))
	s.Router.Delete(prefix+"/me/memory/{memoryID}", api.DeleteOwnerMemory(s.Database))

	s.Router.Get(prefix+"/me/workspaces/{workspaceID}/threads", api.ListOwnerWorkspaceThreads(s.Database))
	s.Router.Put(prefix+"/me/workspaces/{workspaceID}/threads", api.PutOwnerWorkspaceThread(s.Database))
	s.Router.Delete(prefix+"/me/workspaces/{workspaceID}/threads/{threadID}", api.DeleteOwnerWorkspaceThread(s.Database))

	s.Router.Get(prefix+"/me/agent-sessions", api.ListOwnerAgentSessions(s.Database))
	s.Router.Put(prefix+"/me/agent-sessions", api.PutOwnerAgentSession(s.Database))
	s.Router.Delete(prefix+"/me/agent-sessions/{sessionID}", api.DeleteOwnerAgentSession(s.Database))
	s.Router.Get(prefix+"/me/agent-sessions/{sessionID}/turns", api.ListOwnerAgentTurns(s.Database))
	s.Router.Put(prefix+"/me/agent-sessions/{sessionID}/turns", api.PutOwnerAgentTurns(s.Database))

	s.Router.Get(prefix+"/me/queued-messages", api.ListQueuedMessages(s.Database))
	s.Router.Post(prefix+"/me/queued-messages", api.SendQueuedMessage(s.Database, s.Realtime))
	s.Router.Put(prefix+"/me/queued-messages/order", api.OrderQueuedMessages(s.Database))
	s.Router.Delete(prefix+"/me/queued-messages/{messageID}", api.CancelQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/take", api.TakeQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/finish", api.FinishQueuedMessage(s.Database))
	s.Router.Get(prefix+"/me/queued-attachments/{attachmentID}", api.GetQueuedAttachment(s.Database))
	s.Router.Put(prefix+"/me/queued-attachments/{attachmentID}", api.PutQueuedAttachment(s.Database))

	s.Router.Post(prefix+"/me/computers/{deviceID}/requests", api.AskComputer(s.Database, s.Realtime))
	s.Router.Post(prefix+"/me/files/transfers", api.CreateFileTransfer(s.Database, s.Realtime))
	s.Router.Delete(prefix+"/me/files/transfers/{transferID}", api.StopFileTransfer(s.Database, s.Realtime))
	s.Router.Put(prefix+"/me/files/transfers/{transferID}/parts/{part}", api.SendFilePart(s.Database, s.Realtime))
	s.Router.Get(prefix+"/me/files/transfers/{transferID}/parts/{part}", api.ReceiveFilePart(s.Database, s.Realtime))

	s.Router.Get(prefix+"/me/bots", api.ListOwnerBots(s.Database))
	s.Router.Put(prefix+"/me/bots", api.PutOwnerBot(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/mentions", api.ListOwnerBotMentions(s.Database))
	s.Router.Patch(prefix+"/me/bots/{botID}/mentions/{mentionID}", api.UpdateOwnerBotMention(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/mentions/{mentionID}/publish", api.PublishOwnerBotMention(s.Database))

}
