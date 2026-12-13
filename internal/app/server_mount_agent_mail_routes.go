package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountAgentMailRoutes(prefix string, mail *api.AgentMailService) {
	s.Router.MethodFunc(http.MethodGet, prefix+"/projects/{projectID}/mailbox", mail.Mailbox())
	s.Router.MethodFunc(http.MethodPost, prefix+"/projects/{projectID}/mailbox", mail.Mailbox())
	s.Router.MethodFunc(http.MethodPost, prefix+"/projects/{projectID}/mailbox/{messageID}/read", mail.MailRead())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/agents/{agentID}/wake", mail.AgentWake())
}
