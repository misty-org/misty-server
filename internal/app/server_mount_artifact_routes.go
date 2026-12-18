package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountArtifactRoutes(prefix string, artifacts *api.SpaceArtifactService) {
	artifacts.MountPersonalLibrary(s.Router, prefix)
	base := prefix + "/spaces/{spaceID}/artifacts"
	artifact := base + "/{artifactID}"
	s.Router.MethodFunc(http.MethodGet, base, artifacts.ListArtifacts())
	s.Router.MethodFunc(http.MethodPost, base, artifacts.CreateArtifact())
	s.Router.MethodFunc(http.MethodPost, base+"/uploads", artifacts.StartArtifactUpload())
	s.Router.MethodFunc(http.MethodPost, base+"/uploads/{uploadID}/complete", artifacts.CompleteArtifactUpload())
	s.Router.MethodFunc(http.MethodGet, artifact, artifacts.GetArtifact())
	s.Router.MethodFunc(http.MethodPatch, artifact, artifacts.UpdateArtifact())
	s.Router.MethodFunc(http.MethodDelete, artifact, artifacts.DeleteArtifact())
	s.Router.MethodFunc(http.MethodGet, artifact+"/content", artifacts.ArtifactContent())
	s.Router.MethodFunc(http.MethodGet, artifact+"/versions", artifacts.ArtifactVersions())
	s.Router.MethodFunc(http.MethodPost, artifact+"/versions", artifacts.AddArtifactVersion())
	s.Router.MethodFunc(http.MethodPost, artifact+"/versions/clear", artifacts.ClearArtifactVersions())
	s.Router.MethodFunc(http.MethodPost, artifact+"/versions/{version}/restore", artifacts.RestoreArtifactVersion())
	s.Router.MethodFunc(http.MethodDelete, artifact+"/versions/{version}", artifacts.DeleteArtifactVersion())
	s.Router.MethodFunc(http.MethodGet, artifact+"/publications", artifacts.ListPublishedArtifacts())
	s.Router.MethodFunc(http.MethodPost, artifact+"/publications", artifacts.PublishArtifact())
	s.Router.MethodFunc(http.MethodDelete, artifact+"/publications/{slug}", artifacts.RevokePublishedArtifact())
}
