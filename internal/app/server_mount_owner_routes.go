package app

import api "github.com/misty-org/misty-server/internal/platform/httpapi"

func (s *Server) mountOwnerSyncAndVaultRoutes(prefix string) {
	s.Router.Get(prefix+"/me/capabilities", api.GetCapabilities(s.Database))

	s.Router.Get(prefix+"/me/device-keys", api.ListDeviceKeys(s.Database))
	s.Router.Put(prefix+"/me/device-keys", api.PutDeviceKey(s.Database))
	s.Router.Post(prefix+"/me/devices/{deviceID}/revoke", api.RevokeDevice(s.Database, s.Realtime))

	s.Router.Get(prefix+"/me/recovery-bundle", api.GetRecoveryBundle(s.Database))
	s.Router.Put(prefix+"/me/recovery-bundle", api.PutRecoveryBundle(s.Database))

	s.Router.Get(prefix+"/me/encrypted-blobs", api.ListEncryptedBlobs(s.Database))
	s.Router.Put(prefix+"/me/encrypted-blobs", api.PutEncryptedBlob(s.Database))
	s.Router.Delete(prefix+"/me/encrypted-blobs", api.DeleteEncryptedBlob(s.Database))
	s.Router.Get(prefix+"/me/encrypted-blobs/{blobID}", api.GetEncryptedBlob(s.Database))

	s.Router.Get(prefix+"/me/memory", api.ListOwnerMemory(s.Database))
	s.Router.Post(prefix+"/me/memory", api.CreateOwnerMemory(s.Database))
	s.Router.Patch(prefix+"/me/memory/{memoryID}", api.UpdateOwnerMemory(s.Database))
	s.Router.Delete(prefix+"/me/memory/{memoryID}", api.DeleteOwnerMemory(s.Database))

	s.Router.Get(prefix+"/me/workspaces", api.ListOwnerWorkspaces(s.Database))
	s.Router.Put(prefix+"/me/workspaces", api.PutOwnerWorkspace(s.Database))
	s.Router.Get(prefix+"/me/workspaces/{workspaceID}/threads", api.ListOwnerWorkspaceThreads(s.Database))
	s.Router.Put(prefix+"/me/workspaces/{workspaceID}/threads", api.PutOwnerWorkspaceThread(s.Database))
	s.Router.Delete(prefix+"/me/workspaces/{workspaceID}/threads/{threadID}", api.DeleteOwnerWorkspaceThread(s.Database))

	s.Router.Get(prefix+"/me/agent-sessions", api.ListOwnerAgentSessions(s.Database))
	s.Router.Put(prefix+"/me/agent-sessions", api.PutOwnerAgentSession(s.Database))
	s.Router.Delete(prefix+"/me/agent-sessions/{sessionID}", api.DeleteOwnerAgentSession(s.Database))

	s.Router.Post(prefix+"/me/runs", api.CreateOwnerRun(s.Database))
	s.Router.Get(prefix+"/me/runs/{runID}/events", api.ListOwnerRunEvents(s.Database))
	s.Router.Post(prefix+"/me/runs/{runID}/events", api.AppendOwnerRunEvents(s.Database))

	s.Router.Get(prefix+"/me/bots", api.ListOwnerBots(s.Database))
	s.Router.Put(prefix+"/me/bots", api.PutOwnerBot(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/delegations", api.ListOwnerBotDelegations(s.Database))
	s.Router.Put(prefix+"/me/bots/{botID}/delegations", api.PutOwnerBotDelegation(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/mentions", api.ListOwnerBotMentions(s.Database))
	s.Router.Patch(prefix+"/me/bots/{botID}/mentions/{mentionID}", api.UpdateOwnerBotMention(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/mentions/{mentionID}/publish", api.PublishOwnerBotMention(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/schedules", api.ListOwnerBotSchedules(s.Database))
	s.Router.Put(prefix+"/me/bots/{botID}/schedules", api.PutOwnerBotSchedule(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/schedules/{scheduleID}/claim", api.ClaimOwnerBotScheduleRun(s.Database))

}
