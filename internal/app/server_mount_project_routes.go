package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

// mountSpaceProjectRoutes serves what a Space's teams share beside their tasks: projects, cycles, saved views, and
// each person's own inbox and favorites.
func (s *Server) mountSpaceProjectRoutes(prefix string, spaces *api.SpacesService) {
	space := prefix + "/spaces/{spaceID}"
	s.Router.Get(space+"/projects", spaces.SpaceProjects())
	s.Router.Post(space+"/projects", spaces.CreateSpaceProject())
	s.Router.Get(space+"/projects/{projectID}", spaces.GuardTaskContent("project", "projectID", spaces.SpaceProject()))
	s.Router.Patch(space+"/projects/{projectID}", spaces.GuardTaskContent("project", "projectID", spaces.UpdateSpaceProject()))
	s.Router.Delete(space+"/projects/{projectID}", spaces.GuardTaskContent("project", "projectID", spaces.DeleteSpaceProject()))
	s.Router.Post(space+"/projects/{projectID}/updates", spaces.GuardTaskContent("project", "projectID", spaces.CreateSpaceProjectUpdate()))
	s.Router.Get(space+"/projects/{projectID}/workflows", spaces.GuardTaskContent("project", "projectID", spaces.SpaceProjectWorkflows()))
	s.Router.Post(space+"/projects/{projectID}/workflows", spaces.GuardTaskContent("project", "projectID", spaces.CreateSpaceProjectWorkflow()))
	s.Router.Get(space+"/projects/{projectID}/workflows/{workflowID}", spaces.GuardTaskContent("project", "projectID", spaces.SpaceProjectWorkflow()))
	s.Router.Patch(space+"/projects/{projectID}/workflows/{workflowID}", spaces.GuardTaskContent("project", "projectID", spaces.UpdateSpaceProjectWorkflow()))
	s.Router.Delete(space+"/projects/{projectID}/workflows/{workflowID}", spaces.GuardTaskContent("project", "projectID", spaces.DeleteSpaceProjectWorkflow()))
	s.Router.Get(space+"/project-updates", spaces.SpaceProjectUpdates())
	s.Router.Patch(space+"/project-updates/{updateID}", spaces.UpdateSpaceProjectUpdate())
	s.Router.Delete(space+"/project-updates/{updateID}", spaces.DeleteSpaceProjectUpdate())
	s.Router.Get(space+"/task-resources", spaces.SpaceTaskResources())
	s.Router.Post(space+"/task-resources", spaces.CreateSpaceTaskResource())
	s.Router.Delete(space+"/task-resources/{resourceID}", spaces.DeleteSpaceTaskResource())
	s.Router.Get(space+"/team-cycles", spaces.SpaceTeamCycles())
	s.Router.Patch(space+"/team-cycles/{cycleID}", spaces.UpdateSpaceTeamCycle())
	s.Router.Get(space+"/team-cycles/{cycleID}/days", spaces.SpaceTeamCycleDays())
	s.Router.Post(space+"/task-labels/{labelID}/merge", spaces.MergeSpaceTaskLabel())
	s.Router.Get(space+"/tasks/{taskID}/descriptions", spaces.GuardTaskContent("task", "taskID", spaces.SpaceTaskTexts()))
	s.Router.Get(space+"/task-views", spaces.SpaceTaskViews())
	s.Router.Post(space+"/task-views", spaces.CreateSpaceTaskView())
	s.Router.Patch(space+"/task-views/{viewID}", spaces.UpdateSpaceTaskView())
	s.Router.Delete(space+"/task-views/{viewID}", spaces.DeleteSpaceTaskView())
	s.Router.Get(space+"/task-favorites", spaces.SpaceTaskFavorites())
	s.Router.Put(space+"/task-favorites", spaces.SetSpaceTaskFavorites())
	s.Router.Get(space+"/task-inbox", spaces.SpaceTaskInbox())
	s.Router.Delete(space+"/task-inbox", spaces.ClearSpaceTaskInbox())
	s.Router.Post(space+"/task-inbox/read", spaces.ReadSpaceTaskInbox())
	s.Router.Post(space+"/task-inbox/restore", spaces.RestoreSpaceTaskInbox())
	s.Router.Patch(space+"/task-inbox/{itemID}", spaces.UpdateSpaceTaskInboxItem())
	s.Router.Delete(space+"/task-inbox/{itemID}", spaces.DeleteSpaceTaskInboxItem())
	s.Router.Get(space+"/task-subscriptions", spaces.SpaceTaskSubscriptions())
	s.Router.Put(space+"/tasks/{taskID}/subscription", spaces.GuardTaskContent("task", "taskID", spaces.SpaceTaskSubscription()))
	s.Router.Put(space+"/tasks/{taskID}/reminder", spaces.GuardTaskContent("task", "taskID", spaces.RemindOfSpaceTask()))
	s.Router.Put(space+"/task-comments/{commentID}/reactions", spaces.GuardTaskContent("comment", "commentID", spaces.SpaceTaskReaction()))
}
