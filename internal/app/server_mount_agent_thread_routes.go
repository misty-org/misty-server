package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountAgentThreadRoutes(prefix string, threads *api.AgentThreadService) {
	base := prefix + "/spaces/{spaceID}/conversations/{conversationID}/agent-threads"
	memory := prefix + "/spaces/{spaceID}/conversations/{conversationID}/memory"
	s.Router.MethodFunc(http.MethodGet, memory, threads.ChannelMemory())
	s.Router.MethodFunc(http.MethodPut, memory, threads.ChannelMemory())
	s.Router.MethodFunc(http.MethodDelete, memory, threads.ChannelMemory())
	thread := base + "/{threadID}"
	s.Router.MethodFunc(http.MethodGet, prefix+"/spaces/{spaceID}/agent-threads", threads.SpaceThreads())
	s.Router.MethodFunc(http.MethodGet, base, threads.Threads())
	s.Router.MethodFunc(http.MethodPost, base, threads.Threads())
	s.Router.MethodFunc(http.MethodPatch, thread, threads.Thread())
	s.Router.MethodFunc(http.MethodDelete, thread, threads.Thread())
	s.Router.MethodFunc(http.MethodPut, thread+"/members/{userID}", threads.Member())
	s.Router.MethodFunc(http.MethodDelete, thread+"/members/{userID}", threads.Member())
	s.Router.MethodFunc(http.MethodGet, thread+"/messages", threads.Messages())
	s.Router.MethodFunc(http.MethodPost, thread+"/messages", threads.Messages())
	s.Router.MethodFunc(http.MethodPut, thread+"/messages/{messageID}/pin", threads.Pin())
	s.Router.MethodFunc(http.MethodDelete, thread+"/messages/{messageID}/pin", threads.Pin())
	s.Router.MethodFunc(http.MethodGet, thread+"/pins", threads.Pins())
	s.Router.MethodFunc(http.MethodPost, thread+"/turns", threads.Turns())
	s.Router.MethodFunc(http.MethodPatch, thread+"/turns/{messageID}", threads.Turns())
	s.Router.MethodFunc(http.MethodPost, thread+"/lease", threads.Lease())
	s.Router.MethodFunc(http.MethodPost, thread+"/moves", threads.Moves())
	s.Router.MethodFunc(http.MethodPost, thread+"/release", threads.Release())
	s.Router.MethodFunc(http.MethodGet, thread+"/session", threads.Session())
	s.Router.MethodFunc(http.MethodPut, thread+"/session", threads.Session())
	s.Router.MethodFunc(http.MethodGet, thread+"/queue", threads.Queue())
	s.Router.MethodFunc(http.MethodPatch, thread+"/queue/{entryID}", threads.QueueEntry())
	s.Router.MethodFunc(http.MethodDelete, thread+"/queue/{entryID}", threads.QueueEntry())
	s.Router.MethodFunc(http.MethodPost, thread+"/queue/{entryID}/claim", threads.Claim())
	s.Router.MethodFunc(http.MethodPost, thread+"/read", threads.Read())
	s.Router.MethodFunc(http.MethodPut, thread+"/pinned", threads.Pinned())
	s.Router.MethodFunc(http.MethodDelete, thread+"/pinned", threads.Pinned())
	s.Router.MethodFunc(http.MethodPatch, thread+"/lifecycle", threads.Lifecycle())
	s.Router.MethodFunc(http.MethodPost, thread+"/import", threads.Import())
	s.Router.MethodFunc(http.MethodPost, thread+"/import/lease", threads.ImportLease())
	s.Router.MethodFunc(http.MethodPost, thread+"/import/done", threads.ImportDone())
	s.Router.MethodFunc(http.MethodPost, thread+"/chunks/missing", threads.MissingChunks())
	s.Router.MethodFunc(http.MethodGet, thread+"/chunks/{hash}", threads.Chunk())
	s.Router.MethodFunc(http.MethodPut, thread+"/chunks/{hash}", threads.Chunk())
	s.Router.MethodFunc(http.MethodGet, thread+"/folder", threads.Folder())
	s.Router.MethodFunc(http.MethodPut, thread+"/folder", threads.Folder())
	s.Router.MethodFunc(http.MethodGet, thread+"/folder/versions", threads.FolderVersions())
	s.Router.MethodFunc(http.MethodGet, thread+"/folder/versions/{version}", threads.FolderVersion())
}
