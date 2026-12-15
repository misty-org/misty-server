package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountSocialRoutes(prefix string, social *api.SocialService) {
	social.MountGlobalChats(s.Router, prefix, s.LibraryStore)
	s.Router.Get(prefix+"/people/{userID}/avatar", social.PersonAvatar(s.LibraryStore))
	s.Router.Get(prefix+"/people/{userID}/banner", social.PersonBanner(s.LibraryStore))
	s.Router.Get(prefix+"/people/{userID}/shared-spaces", social.SharedSpaces())
	s.Router.Get(prefix+"/blocks", social.Blocked())
	s.Router.Put(prefix+"/blocks/{userID}", social.Block())
	s.Router.Delete(prefix+"/blocks/{userID}", social.Block())
	s.Router.Get(prefix+"/me/status", social.Status())
	s.Router.Put(prefix+"/me/status", social.Status())
	s.Router.Get(prefix+"/statuses", social.Statuses())
	s.Router.Get(prefix+"/me/notices", social.Notices())
	s.Router.Post(prefix+"/me/notices/{noticeID}/seen", social.Notices())
	s.Router.Get(prefix+"/calls/config", social.CallConfig())
	s.Router.Post(prefix+"/calls/{room}/token", s.liveSession(social.CallToken()))
	s.Router.Post(prefix+"/calls/livekit-events", s.LiveKitRooms.Webhook())
	s.Router.Post(prefix+"/calls/{room}/moderate", s.LiveKitRooms.Moderate(s.Database))
	for _, action := range []string{"review", "consent", "address"} {
		s.Router.Post(prefix+"/calls/{room}/agent/"+action, social.CallAgent(s.LiveKitRooms, action))
	}
}
