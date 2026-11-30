package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountSpaceTaskRoutes(prefix string, spaces *api.SpacesService) {
	s.Router.Get(prefix+"/spaces/{spaceID}/projects", spaces.SpaceProjects())
	s.Router.Post(prefix+"/spaces/{spaceID}/projects", spaces.SpaceProjects())
	s.Router.Patch(prefix+"/spaces/{spaceID}/projects/{projectID}", spaces.SpaceProject())
	s.Router.Delete(prefix+"/spaces/{spaceID}/projects/{projectID}", spaces.SpaceProject())
	s.Router.Post(prefix+"/spaces/{spaceID}/projects/{projectID}/pull-requests", spaces.SpaceProjectPullRequests())
	s.Router.Get(prefix+"/spaces/{spaceID}/tasks", spaces.SpaceTasks())
	s.Router.Post(prefix+"/spaces/{spaceID}/tasks", spaces.SpaceTasks())
	s.Router.Get(prefix+"/spaces/{spaceID}/tasks/{taskID}", spaces.SpaceTask())
	s.Router.Patch(prefix+"/spaces/{spaceID}/tasks/{taskID}", spaces.SpaceTask())
	s.Router.Delete(prefix+"/spaces/{spaceID}/tasks/{taskID}", spaces.SpaceTask())
	s.Router.Post(prefix+"/spaces/{spaceID}/tasks/{taskID}/comments", spaces.SpaceTaskComments())
	s.Router.Post(prefix+"/spaces/{spaceID}/tasks/{taskID}/pull-requests", spaces.SpaceTaskPullRequest())
	s.Router.Patch(prefix+"/spaces/{spaceID}/task-comments/{commentID}", spaces.SpaceTaskComment())
	s.Router.Delete(prefix+"/spaces/{spaceID}/task-comments/{commentID}", spaces.SpaceTaskComment())
	s.Router.Get(prefix+"/spaces/{spaceID}/task-labels", spaces.SpaceTaskLabels())
	s.Router.Post(prefix+"/spaces/{spaceID}/task-labels", spaces.SpaceTaskLabels())
	s.Router.Patch(prefix+"/spaces/{spaceID}/task-labels/{labelID}", spaces.SpaceTaskLabel())
	s.Router.Delete(prefix+"/spaces/{spaceID}/task-labels/{labelID}", spaces.SpaceTaskLabel())
}
