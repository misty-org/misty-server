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
	f.router.Get(space+"/task-inbox", spaces.SpaceTaskInbox())
	f.router.Delete(space+"/task-inbox", spaces.ClearSpaceTaskInbox())
	f.router.Put(space+"/task-favorites", spaces.SetSpaceTaskFavorites())
	f.router.Get(space+"/task-favorites", spaces.SpaceTaskFavorites())

	team := f.team(f.owner)
	project := artifactJSON[db.SpaceProject](t, f.call(f.owner, http.MethodPost, f.tasks+"/projects",
		map[string]any{"name": "Launch", "team_ids": []string{team.ID}, "lead_user_id": f.member.id}), http.StatusCreated)
	if project.Name != "Launch" || project.LeadUserID != f.member.id || len(project.Milestones) != 0 {
		t.Fatalf("project = %#v", project)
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
