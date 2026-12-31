package app

import (
	"context"
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountSpacesRoutes(prefix string, spaces *api.SpacesService, realtime *api.RealtimeService) {
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces", api.ConditionalGET(spaces.Spaces()))
	s.Router.Get(prefix+"/search", spaces.Search())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces", spaces.Spaces())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}", spaces.Space())
	s.Router.MethodFunc(http.MethodPatch, prefix+"/spaces/{spaceID}", spaces.Space())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}", spaces.Space())
	s.Router.Get(prefix+"/spaces/{spaceID}/members", spaces.Members())
	s.Router.Put(prefix+"/spaces/{spaceID}/members/{userID}/roles", spaces.MemberRoles())
	s.mountSpaceTaskRoutes(prefix, spaces)
	s.mountSpaceProjectRoutes(prefix, spaces)
	s.Router.Get(prefix+"/spaces/{spaceID}/roles", spaces.Roles())
	s.Router.Post(prefix+"/spaces/{spaceID}/roles", spaces.Roles())
	s.Router.Put(prefix+"/spaces/{spaceID}/roles/order", spaces.RoleOrder())
	s.Router.Patch(prefix+"/spaces/{spaceID}/roles/{roleID}", spaces.Role())
	s.Router.Delete(prefix+"/spaces/{spaceID}/roles/{roleID}", spaces.Role())
	s.Router.Get(prefix+"/spaces/{spaceID}/members/{userID}/avatar", spaces.MemberAvatar())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/avatar", spaces.SpaceAvatar())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/avatar", spaces.SpaceAvatar())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/avatar", spaces.SpaceAvatar())
	s.Router.Put(prefix+"/spaces/{spaceID}/avatar/decoration", spaces.SpaceAvatarDecoration())
	s.Router.Post(prefix+"/spaces/invitations/{inviteID}/{action}", spaces.SpaceInvitationResponse())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/invitations", spaces.Invite())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/invitations", spaces.Invite())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/invitations/{inviteID}/resend", spaces.SpaceInvitationItem())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/invitations/{inviteID}", spaces.SpaceInvitationItem())
	s.Router.MethodFunc(http.MethodGet, prefix+"/space-invitations/{token}", spaces.SpaceInvitationToken())
	s.Router.MethodFunc(http.MethodPost, prefix+"/space-invitations/{token}", spaces.SpaceInvitationToken())
	s.Router.Delete(prefix+"/spaces/{spaceID}/members/{userID}", spaces.RemoveMember())
	s.Router.Post(prefix+"/spaces/{spaceID}/leave", spaces.LeaveSpace())
	s.Router.Post(prefix+"/spaces/{spaceID}/transfer", spaces.TransferOwner())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/messages", api.ConditionalGET(spaces.Messages()))
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/messages", spaces.Messages())
	s.Router.Get(prefix+"/spaces/{spaceID}/messages/search", spaces.SearchMessages())
	s.Router.Get(prefix+"/spaces/{spaceID}/messages/{messageID}/around", spaces.MessagesAround())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/conversations", spaces.Conversations())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/conversations", spaces.Conversations())
	s.Router.Post(prefix+"/spaces/{spaceID}/channels/import", spaces.ImportSpaceChannels())
	s.Router.Delete(prefix+"/spaces/{spaceID}/channels/import/{batchID}", spaces.UndoSpaceChannelsImport())
	s.Router.Post(prefix+"/spaces/{spaceID}/conversations/{conversationID}/hide", spaces.HideConversation())
	s.Router.MethodFunc(http.MethodPatch, prefix+"/spaces/{spaceID}/conversations/{conversationID}", spaces.Conversation())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/conversations/{conversationID}", spaces.Conversation())
	s.Router.Put(prefix+"/spaces/{spaceID}/conversations/{conversationID}/overwrites", spaces.ConversationOverwrites())
	s.Router.Put(prefix+"/spaces/{spaceID}/conversations/{conversationID}/place", spaces.ConversationPlace())
	s.Router.Post(prefix+"/spaces/{spaceID}/categories", spaces.ChannelCategories())
	s.Router.Patch(prefix+"/spaces/{spaceID}/categories/{categoryID}", spaces.ChannelCategory())
	s.Router.Delete(prefix+"/spaces/{spaceID}/categories/{categoryID}", spaces.ChannelCategory())
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages", spaces.ConversationMessages())
	s.Router.MethodFunc(http.MethodPost, prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages", spaces.ConversationMessages())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}", spaces.ConversationMessage())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}", spaces.ConversationMessage())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/reactions/{emoji}", spaces.ConversationMessageReaction())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/reactions/{emoji}", spaces.ConversationMessageReaction())
	s.Router.Post(prefix+"/spaces/{spaceID}/conversations/{conversationID}/read", spaces.MarkConversationRead())
	s.Router.Get(prefix+"/spaces/{spaceID}/threads", spaces.Threads())
	s.Router.Get(prefix+"/spaces/{spaceID}/messages/{messageID}/replies", spaces.ThreadReplies())
	s.Router.Post(prefix+"/spaces/{spaceID}/messages/{messageID}/thread/read", spaces.ThreadRead())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/messages/{messageID}", spaces.Message())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/messages/{messageID}", spaces.Message())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/messages/{messageID}/reactions/{emoji}", spaces.MessageReaction())
	s.Router.MethodFunc(http.MethodDelete, prefix+"/spaces/{spaceID}/messages/{messageID}/reactions/{emoji}", spaces.MessageReaction())
	s.Router.Post(prefix+"/spaces/{spaceID}/read", spaces.MarkRead())
	s.Router.Put(prefix+"/spaces/{spaceID}/messages/{messageID}/pin", spaces.MessagePin())
	s.Router.Delete(prefix+"/spaces/{spaceID}/messages/{messageID}/pin", spaces.MessagePin())
	s.Router.Get(prefix+"/spaces/{spaceID}/pins", spaces.Pins())
	s.Router.Put(prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/pin", spaces.MessagePin())
	s.Router.Delete(prefix+"/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/pin", spaces.MessagePin())
	s.Router.Get(prefix+"/spaces/{spaceID}/conversations/{conversationID}/pins", spaces.Pins())
	s.Router.Post(prefix+"/spaces/{spaceID}/messages/{messageID}/bot-mentions", spaces.CreateSpaceBotMention())
	s.Router.Post(prefix+"/spaces/{spaceID}/reports", spaces.CreateReport())
	s.Router.Get(prefix+"/spaces/{spaceID}/reports", spaces.Reports())
	s.Router.Patch(prefix+"/spaces/{spaceID}/reports/{reportID}", spaces.SettleReport())

	// Team approval rule history, team skills/MCP servers & team model guide (TEAM-09, TEAM-10, TEAM-11).
	teamEnv := prefix + "/spaces/{spaceID}/team-env"
	s.Router.Get(teamEnv, api.GetSpaceTeamEnvironment(s.Database))
	s.Router.Get(teamEnv+"/policy", api.GetSpaceTeamApprovalPolicy(s.Database))
	s.Router.Put(teamEnv+"/policy", api.SaveSpaceTeamApprovalPolicy(s.Database))
	s.Router.Get(teamEnv+"/policy/history", api.ListSpacePermissionHistory(s.Database))
	s.Router.Post(teamEnv+"/policy/history/{historyID}/restore", api.RestoreSpacePermissionHistory(s.Database))
	s.Router.Get(teamEnv+"/skills", api.ListSpaceTeamSkills(s.Database))
	s.Router.Post(teamEnv+"/skills", api.CreateSpaceTeamSkill(s.Database))
	s.Router.Patch(teamEnv+"/skills/{skillID}", api.UpdateSpaceTeamSkill(s.Database))
	s.Router.Delete(teamEnv+"/skills/{skillID}", api.DeleteSpaceTeamSkill(s.Database))
	s.Router.Get(teamEnv+"/mcp-servers", api.ListSpaceTeamMcpServers(s.Database))
	s.Router.Post(teamEnv+"/mcp-servers", api.CreateSpaceTeamMcpServer(s.Database))
	s.Router.Patch(teamEnv+"/mcp-servers/{serverID}", api.UpdateSpaceTeamMcpServer(s.Database))
	s.Router.Delete(teamEnv+"/mcp-servers/{serverID}", api.DeleteSpaceTeamMcpServer(s.Database))
	s.Router.Get(teamEnv+"/model-guide", api.GetSpaceTeamModelGuide(s.Database))
	s.Router.Put(teamEnv+"/model-guide", api.SaveSpaceTeamModelGuide(s.Database))

	// Unified artifact, canvas & HTML comments + page @mention notices (TEAM-20..23).
	if comments, err := api.NewArtifactCommentsService(s.Database); err == nil {
		space := prefix + "/spaces/{spaceID}"
		s.Router.Get(space+"/artifacts/{artifactID}/comments", comments.ListArtifactComments())
		s.Router.Post(space+"/artifacts/{artifactID}/comments", comments.CreateArtifactComment())
		s.Router.Get(space+"/comments", comments.ListSpaceComments())
		s.Router.Post(space+"/comments/{threadID}/replies", comments.CreateArtifactCommentReply())
		s.Router.Post(space+"/comments/{threadID}/resolve", comments.ResolveArtifactComment())
		s.Router.Post(space+"/comments/{threadID}/reopen", comments.ReopenArtifactComment())
		s.Router.Delete(space+"/comments/{threadID}", comments.DeleteArtifactComment())
		s.Router.Post(space+"/pages/{pageID}/comment-mentions", comments.NotifyPageCommentMentions())
	}

	s.mountSocialRoutes(prefix, api.NewSocialService(s.Database, realtime))
	s.Router.Post(prefix+"/realtime/tickets", s.liveSession(realtime.Ticket()))
	s.Router.Get(prefix+"/realtime", realtime.Connect())
}

func (s *Server) StartRealtime() error {
	if s.Realtime == nil {
		return nil
	}
	return s.Realtime.Start()
}

func (s *Server) CleanupExpiredLibraryData(ctx context.Context, limit int) (int, error) {
	if s.Library == nil {
		return 0, nil
	}
	return s.Library.CleanupExpired(ctx, limit)
}
