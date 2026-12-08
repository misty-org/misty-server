package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountProjectKeyRoutes(prefix string, keys *api.ProjectKeyService) {
	project := prefix + "/projects/{projectID}/keys"
	s.Router.MethodFunc(http.MethodGet, project, keys.Keys())
	s.Router.MethodFunc(http.MethodPost, project+"/genesis", keys.Genesis())
	s.Router.MethodFunc(http.MethodPost, project+"/restart", keys.Restart())
	s.Router.MethodFunc(http.MethodPost, project+"/claim", keys.ClaimKeyPackage())
	s.Router.MethodFunc(http.MethodPost, project+"/commits", keys.PostCommit())
	s.Router.MethodFunc(http.MethodGet, project+"/messages", keys.Messages())
	s.Router.MethodFunc(http.MethodGet, project+"/history", keys.History())
	s.Router.MethodFunc(http.MethodPut, project+"/sealed", keys.PutSealedProjectKey())
	s.Router.MethodFunc(http.MethodPost, prefix+"/me/devices/confirm", keys.ConfirmDevice())
	s.Router.MethodFunc(http.MethodPost, prefix+"/me/devices/key-packages", keys.PublishKeyPackages())
	s.Router.MethodFunc(http.MethodGet, prefix+"/me/recovery-key", keys.RecoveryKey())
	s.Router.MethodFunc(http.MethodPut, prefix+"/me/recovery-key", keys.RecoveryKey())
	s.Router.MethodFunc(http.MethodGet, prefix+"/me/sealed-project-keys", keys.SealedProjectKeys())
	s.Router.MethodFunc(http.MethodGet, prefix+"/projects/{projectID}/mailbox", keys.Mailbox())
	s.Router.MethodFunc(http.MethodPost, prefix+"/projects/{projectID}/mailbox", keys.Mailbox())
	s.Router.MethodFunc(http.MethodPost, prefix+"/projects/{projectID}/mailbox/{messageID}/read", keys.MailRead())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/agents/{agentID}/wake", keys.AgentWake())
	memory := prefix + "/projects/{projectID}/memory/{agentID}"
	s.Router.MethodFunc(http.MethodGet, memory, keys.Memory())
	s.Router.MethodFunc(http.MethodPut, memory+"/{person}/{name}", keys.MemoryFile())
	s.Router.MethodFunc(http.MethodDelete, memory+"/{person}/{name}", keys.MemoryFile())
}
