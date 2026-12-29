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
	s.Router.Get(one+"/chats", shared.Chats())
	s.Router.Post(one+"/chats", shared.StartChat())
	s.Router.Get(one+"/chats/{chatID}/turns", shared.Turns())
	s.Router.Get(one+"/queue", shared.Queue())
	s.Router.Put(one+"/queue", shared.Order())
	s.Router.Post(one+"/turns", shared.Ask())
	s.Router.Post(one+"/turns/{turnID}/cancel", shared.Cancel())
	s.Router.Post(one+"/next", shared.Next())
	s.Router.Put(one+"/turns/{turnID}", shared.Show())
	s.Router.Post(one+"/turns/{turnID}/heartbeat", shared.Keep())
	s.Router.Post(one+"/turns/{turnID}/finish", shared.Finish())
}
