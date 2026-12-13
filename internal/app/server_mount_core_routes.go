package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountCoreRoutes(prefix string) {
	core := api.NewCoreRelay(s.Database, api.CoreRelayConfigFromEnv())
	s.Router.Post(prefix+"/core/chat/completions", s.liveSession(core.ChatCompletions()))
	s.Router.Post(prefix+"/core/transcription-token", s.liveSession(core.TranscriptionToken()))
}
