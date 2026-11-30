package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountArtifactRoutes(prefix string, artifacts *api.SpaceArtifactService) {
	base := prefix + "/spaces/{spaceID}/artifacts"
	artifact := base + "/{artifactID}"
	s.Router.MethodFunc(http.MethodGet, base, artifacts.ListArtifacts())
	s.Router.MethodFunc(http.MethodPost, base, artifacts.CreateArtifact())
	s.Router.MethodFunc(http.MethodPost, base+"/uploads", artifacts.StartArtifactUpload())
	s.Router.MethodFunc(http.MethodPost, base+"/uploads/{uploadID}/complete", artifacts.CompleteArtifactUpload())
	s.Router.MethodFunc(http.MethodGet, artifact, artifacts.GetArtifact())
	s.Router.MethodFunc(http.MethodPatch, artifact, artifacts.RenameArtifact())
	s.Router.MethodFunc(http.MethodDelete, artifact, artifacts.DeleteArtifact())
	s.Router.MethodFunc(http.MethodGet, artifact+"/content", artifacts.ArtifactContent())
	s.Router.MethodFunc(http.MethodGet, artifact+"/versions", artifacts.ArtifactVersions())
	s.Router.MethodFunc(http.MethodPost, artifact+"/versions", artifacts.AddArtifactVersion())
	s.Router.MethodFunc(http.MethodPost, artifact+"/versions/clear", artifacts.ClearArtifactVersions())
	s.Router.MethodFunc(http.MethodPost, artifact+"/versions/{version}/restore", artifacts.RestoreArtifactVersion())
	s.Router.MethodFunc(http.MethodDelete, artifact+"/versions/{version}", artifacts.DeleteArtifactVersion())

	memory := prefix + "/spaces/{spaceID}/agents/{agentID}/memory"
	s.Router.MethodFunc(http.MethodGet, memory, artifacts.AgentMemory())
	s.Router.MethodFunc(http.MethodPut, memory+"/{name}", artifacts.PutAgentMemory())
	s.Router.MethodFunc(http.MethodDelete, memory+"/{name}", artifacts.DeleteAgentMemory())
}

func (s *Server) mountBlobRoutes(prefix string, store *api.DiskLibraryObjectStore) {
	s.Router.MethodFunc(http.MethodGet, prefix+api.BlobRoutePattern, store.ServeBlob())
	s.Router.MethodFunc(http.MethodHead, prefix+api.BlobRoutePattern, store.ServeBlob())
	s.Router.MethodFunc(http.MethodPut, prefix+api.BlobRoutePattern, store.ServeBlob())
}
