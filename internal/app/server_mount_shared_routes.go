package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

// Projects a Space's people work in together, with their agents taking turns.
func (s *Server) mountSharedWorkspaceRoutes(prefix string) {
	shared := api.NewSharedWorkspaces(s.Database, s.Realtime)
	all := prefix + "/spaces/{spaceID}/shared-workspaces"
	one := all + "/{workspaceID}"
	s.Router.Get(all, shared.List())
	s.Router.Post(all, shared.Create())
	s.Router.Get(one, shared.Get())
	s.Router.Patch(one, shared.Change())
	s.Router.Put(one+"/me", shared.Join())
	s.Router.Delete(one+"/me", shared.Leave())
	s.Router.Patch(one+"/me/question-sharing", shared.SetQuestionSharing())
	s.Router.Get(one+"/chats", shared.Chats())
	s.Router.Post(one+"/chats", shared.StartChat())
	s.Router.Get(one+"/chats/{chatID}/turns", shared.Turns())
	s.Router.Get(one+"/queue", shared.Queue())
	s.Router.Put(one+"/queue", shared.Order())
	s.Router.Post(one+"/turns", shared.Ask())
	s.Router.Post(one+"/turns/{turnID}/cancel", shared.Cancel())
	s.Router.Post(one+"/turns/{turnID}/questions/{requestID}/answer", shared.AnswerQuestion())
	s.Router.Post(one+"/next", shared.Next())
	s.Router.Put(one+"/turns/{turnID}", shared.Show())
	s.Router.Post(one+"/turns/{turnID}/heartbeat", shared.Keep())
	s.Router.Post(one+"/turns/{turnID}/finish", shared.Finish())

	// Scoped access, team sharing & batch invites (TEAM-01, TEAM-04).
	s.Router.Get(one+"/access", shared.GetAccess())
	s.Router.Put(one+"/access/scope", shared.SetScope())
	s.Router.Post(one+"/invites", shared.BatchInvite())
	s.Router.Delete(one+"/invites/{inviteID}", shared.CancelInvite())
	s.Router.Delete(one+"/access/members/{memberUserID}", shared.RemoveAccessMember())
	s.Router.Post(one+"/access/teams", shared.AddAccessTeam())
	s.Router.Delete(one+"/access/teams/{teamID}", shared.RemoveAccessTeam())
	s.Router.Get(prefix+"/me/shared-workspace-invites", shared.IncomingInvites())
	s.Router.Post(prefix+"/me/shared-workspace-invites/{inviteID}/{action}", shared.RespondInvite())

	// 7-day ownership transfers to another person or team (TEAM-07).
	transfers := prefix + "/spaces/{spaceID}/shared-workspace-transfers"
	s.Router.Get(transfers, shared.ListSpaceTransfers())
	s.Router.Get(one+"/transfers", shared.ListWorkspaceTransfers())
	s.Router.Post(one+"/transfers", shared.CreateTransfer())
	s.Router.Post(transfers+"/{transferID}/accept", shared.AcceptTransfer())
	s.Router.Post(transfers+"/{transferID}/decline", shared.DeclineTransfer())
	s.Router.Post(transfers+"/{transferID}/cancel", shared.CancelTransfer())

	// Reactions, live typing & teammate-waiting push alerts (TEAM-14, TEAM-17).
	s.Router.Get(one+"/reactions", shared.Reactions())
	s.Router.Post(one+"/turns/{turnID}/reactions", shared.AddReaction())
	s.Router.Delete(one+"/turns/{turnID}/reactions/{emoji}", shared.RemoveReaction())
	s.Router.Post(one+"/typing", shared.Typing())
	s.Router.Post(one+"/waiting-alert", shared.WaitingAlert())
}
