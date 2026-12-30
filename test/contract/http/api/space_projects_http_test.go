package api

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func TestProjectRoutesServeProjectsViewsAndTheInbox(t *testing.T) {
	f := newTaskFixture(t, "projects")
	spaces := NewSpacesService(f.database)
	space := "/spaces/{spaceID}"
	f.router.Get(space+"/projects", spaces.SpaceProjects())
	f.router.Post(space+"/projects", spaces.CreateSpaceProject())
	f.router.Get(space+"/projects/{projectID}", spaces.GuardTaskContent("project", "projectID", spaces.SpaceProject()))
	f.router.Patch(space+"/projects/{projectID}", spaces.GuardTaskContent("project", "projectID", spaces.UpdateSpaceProject()))
	f.router.Delete(space+"/projects/{projectID}", spaces.GuardTaskContent("project", "projectID", spaces.DeleteSpaceProject()))
	f.router.Post(space+"/projects/{projectID}/updates", spaces.CreateSpaceProjectUpdate())
	f.router.Get(space+"/projects/{projectID}/workflows", spaces.GuardTaskContent("project", "projectID", spaces.SpaceProjectWorkflows()))
	f.router.Post(space+"/projects/{projectID}/workflows", spaces.GuardTaskContent("project", "projectID", spaces.CreateSpaceProjectWorkflow()))
	f.router.Get(space+"/projects/{projectID}/workflows/{workflowID}", spaces.GuardTaskContent("project", "projectID", spaces.SpaceProjectWorkflow()))
	f.router.Patch(space+"/projects/{projectID}/workflows/{workflowID}", spaces.GuardTaskContent("project", "projectID", spaces.UpdateSpaceProjectWorkflow()))
	f.router.Delete(space+"/projects/{projectID}/workflows/{workflowID}", spaces.GuardTaskContent("project", "projectID", spaces.DeleteSpaceProjectWorkflow()))
	f.router.Get(space+"/task-inbox", spaces.SpaceTaskInbox())
	f.router.Delete(space+"/task-inbox", spaces.ClearSpaceTaskInbox())
	f.router.Put(space+"/task-favorites", spaces.SetSpaceTaskFavorites())
	f.router.Get(space+"/task-favorites", spaces.SpaceTaskFavorites())

	team := f.team(f.owner)
	project := artifactJSON[db.SpaceProject](t, f.call(f.owner, http.MethodPost, f.tasks+"/projects",
		map[string]any{
			"name":           "Launch",
			"team_ids":       []string{team.ID},
			"lead_user_id":   f.member.id,
			"repository_url": "https://github.com/misty-org/launch.git",
		}), http.StatusCreated)
	if project.Name != "Launch" || project.LeadUserID != f.member.id || len(project.Milestones) != 0 || project.RepositoryURL != "https://github.com/misty-org/launch.git" {
		t.Fatalf("project = %#v", project)
	}
	wf := artifactJSON[db.SpaceProjectWorkflow](t, f.call(f.owner, http.MethodPost, f.tasks+"/projects/"+project.ID+"/workflows",
		map[string]any{
			"name":            "Release notes",
			"description":     "Weekly notes",
			"definition_json": map[string]any{"blocks": map[string]any{}, "edges": []any{}, "variables": []any{}},
		}), http.StatusCreated)
	if wf.Name != "Release notes" || wf.ProjectID != project.ID {
		t.Fatalf("workflow = %#v", wf)
	}
	wfList := artifactJSON[struct {
		Workflows []db.SpaceProjectWorkflow `json:"workflows"`
	}](t, f.call(f.member, http.MethodGet, f.tasks+"/projects/"+project.ID+"/workflows", nil), http.StatusOK).Workflows
	if len(wfList) != 1 || wfList[0].ID != wf.ID {
		t.Fatalf("workflows = %#v", wfList)
	}
	wfUpdated := artifactJSON[db.SpaceProjectWorkflow](t, f.call(f.member, http.MethodPatch, f.tasks+"/projects/"+project.ID+"/workflows/"+wf.ID,
		map[string]any{"name": "Friday release notes", "revision": wf.Revision}), http.StatusOK)
	if wfUpdated.Name != "Friday release notes" || wfUpdated.Revision != 2 {
		t.Fatalf("updated workflow = %#v", wfUpdated)
	}
	if response := f.call(f.owner, http.MethodDelete, f.tasks+"/projects/"+project.ID+"/workflows/"+wf.ID, nil); response.Code != http.StatusNoContent {
		t.Fatalf("delete workflow = %d: %s", response.Code, response.Body.String())
	}
	artifactJSON[db.SpaceProjectUpdate](t, f.call(f.member, http.MethodPost, f.tasks+"/projects/"+project.ID+"/updates",
		map[string]any{"health": "on_track", "body": "Sailing"}), http.StatusCreated)
	detail := artifactJSON[db.SpaceProjectDetail](t, f.call(f.owner, http.MethodGet, f.tasks+"/projects/"+project.ID, nil), http.StatusOK)
	if detail.Project.Health != "on_track" || len(detail.Updates) != 1 {
		t.Fatalf("detail = %#v", detail)
	}
	if code := artifactCode(t, f.call(f.outsider, http.MethodGet, f.tasks+"/projects/"+project.ID, nil), http.StatusForbidden); code != "forbidden" {
		t.Fatalf("someone outside the Space = %q", code)
	}
	inbox := artifactJSON[struct {
		Items []db.SpaceTaskInboxItem `json:"items"`
	}](t, f.call(f.member, http.MethodGet, f.tasks+"/task-inbox", nil), http.StatusOK).Items
	if len(inbox) != 1 || inbox[0].ProjectID != project.ID {
		t.Fatalf("inbox = %#v", inbox)
	}
	for _, step := range []struct {
		method, path string
		body         any
	}{
		{http.MethodDelete, "/task-inbox?scope=all", nil},
		{http.MethodPut, "/task-favorites", map[string]any{"favorites": []map[string]string{{"kind": "project", "target_id": project.ID}}}},
		{http.MethodDelete, "/projects/" + project.ID, nil},
	} {
		person := f.member
		if response := f.call(person, step.method, f.tasks+step.path, step.body); response.Code != http.StatusNoContent {
			t.Fatalf("%s %s = %d: %s", step.method, step.path, response.Code, response.Body.String())
		}
	}
}
