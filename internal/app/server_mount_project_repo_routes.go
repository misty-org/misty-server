package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountProjectRepoRoutes(prefix string, repos *api.ProjectRepoService, keys *api.ProjectKeyService) {
	base := prefix + "/projects/{projectID}/repo"
	s.Router.MethodFunc(http.MethodGet, base+"/log", repos.Log())
	s.Router.MethodFunc(http.MethodPost, base+"/updates", repos.PushUpdate())
	s.Router.MethodFunc(http.MethodPut, base+"/packs/{packID}", repos.UploadPack())
	s.Router.MethodFunc(http.MethodGet, base+"/packs/{packID}", repos.DownloadPack())
	s.Router.MethodFunc(http.MethodGet, base+"/approvals", repos.Approvals())
	s.Router.MethodFunc(http.MethodPost, base+"/approvals", repos.Approvals())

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
	live := prefix + "/projects/{projectID}/live"
	s.Router.MethodFunc(http.MethodGet, live+"/presence", keys.LivePresence())
	s.Router.MethodFunc(http.MethodPut, live+"/presence", keys.LivePresence())
	s.Router.MethodFunc(http.MethodGet, live+"/branches/{branch}", keys.LiveBranch())
	s.Router.MethodFunc(http.MethodPost, live+"/branches/{branch}", keys.LiveBranch())
	s.Router.MethodFunc(http.MethodPut, live+"/branches/{branch}/snapshot", keys.LiveSnapshot())
	s.Router.MethodFunc(http.MethodGet, prefix+"/projects/{projectID}/mailbox", keys.Mailbox())
	s.Router.MethodFunc(http.MethodPost, prefix+"/projects/{projectID}/mailbox", keys.Mailbox())
	s.Router.MethodFunc(http.MethodPost, prefix+"/projects/{projectID}/mailbox/{messageID}/read", keys.MailRead())
	s.Router.MethodFunc(http.MethodPut, prefix+"/spaces/{spaceID}/agents/{agentID}/wake", keys.AgentWake())
	comments := prefix + "/projects/{projectID}/comments"
	s.Router.MethodFunc(http.MethodGet, comments, keys.Comments())
	s.Router.MethodFunc(http.MethodPost, comments, keys.Comments())
	s.Router.MethodFunc(http.MethodDelete, comments+"/{commentID}", keys.Comment())
	snapshots := prefix + "/projects/{projectID}/snapshots"
	s.Router.MethodFunc(http.MethodGet, snapshots, keys.Snapshots())
	s.Router.MethodFunc(http.MethodPost, snapshots, keys.Snapshots())
	s.Router.MethodFunc(http.MethodGet, snapshots+"/{snapshotID}", keys.Snapshot())
	s.Router.MethodFunc(http.MethodDelete, snapshots+"/{snapshotID}", keys.Snapshot())
	memory := prefix + "/projects/{projectID}/memory/{agentID}"
	s.Router.MethodFunc(http.MethodGet, memory, keys.Memory())
	s.Router.MethodFunc(http.MethodPut, memory+"/{person}/{name}", keys.MemoryFile())
	s.Router.MethodFunc(http.MethodDelete, memory+"/{person}/{name}", keys.MemoryFile())
}
