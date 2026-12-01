package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

type taskTestProject struct {
	ID         string `json:"id"`
	Key        string `json:"key"`
	Name       string `json:"name"`
	GitHubRepo string `json:"github_repo"`
	CanManage  bool   `json:"can_manage"`
}

type taskTestPullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"`
}

type taskTestTask struct {
	ID           string                `json:"id"`
	ProjectID    string                `json:"project_id"`
	Key          string                `json:"key"`
	Title        string                `json:"title"`
	Status       string                `json:"status"`
	Priority     string                `json:"priority"`
	Revision     int64                 `json:"revision"`
	CanManage    bool                  `json:"can_manage"`
	LabelIDs     []string              `json:"label_ids"`
	PullRequests []taskTestPullRequest `json:"pull_requests"`
}

type taskTestComment struct {
	ID           string `json:"id"`
	AuthorUserID string `json:"author_user_id"`
	Body         string `json:"body"`
	CanEdit      bool   `json:"can_edit"`
}

type taskTestDetail struct {
	Task     taskTestTask      `json:"task"`
	Subtasks []taskTestTask    `json:"subtasks"`
	Comments []taskTestComment `json:"comments"`
}

type taskTestLabel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Tone int    `json:"tone"`
}

type taskFixture struct {
	artifactFixture
	helper artifactTestPerson
	tasks  string
}

func newTaskTestRouter(spaces *SpacesService) *chi.Mux {
	router := chi.NewRouter()
	space := "/spaces/{spaceID}"
	router.MethodFunc(http.MethodGet, space+"/projects", spaces.SpaceProjects())
	router.MethodFunc(http.MethodPost, space+"/projects", spaces.SpaceProjects())
	router.MethodFunc(http.MethodPatch, space+"/projects/{projectID}", spaces.SpaceProject())
	router.MethodFunc(http.MethodDelete, space+"/projects/{projectID}", spaces.SpaceProject())
	router.MethodFunc(http.MethodPost, space+"/projects/{projectID}/pull-requests", spaces.SpaceProjectPullRequests())
	router.MethodFunc(http.MethodGet, space+"/tasks", spaces.SpaceTasks())
	router.MethodFunc(http.MethodPost, space+"/tasks", spaces.SpaceTasks())
	router.MethodFunc(http.MethodGet, space+"/tasks/{taskID}", spaces.SpaceTask())
	router.MethodFunc(http.MethodPatch, space+"/tasks/{taskID}", spaces.SpaceTask())
	router.MethodFunc(http.MethodDelete, space+"/tasks/{taskID}", spaces.SpaceTask())
	router.MethodFunc(http.MethodPost, space+"/tasks/{taskID}/comments", spaces.SpaceTaskComments())
	router.MethodFunc(http.MethodPost, space+"/tasks/{taskID}/pull-requests", spaces.SpaceTaskPullRequest())
	router.MethodFunc(http.MethodPatch, space+"/task-comments/{commentID}", spaces.SpaceTaskComment())
	router.MethodFunc(http.MethodDelete, space+"/task-comments/{commentID}", spaces.SpaceTaskComment())
	router.MethodFunc(http.MethodGet, space+"/task-labels", spaces.SpaceTaskLabels())
	router.MethodFunc(http.MethodPost, space+"/task-labels", spaces.SpaceTaskLabels())
	router.MethodFunc(http.MethodPatch, space+"/task-labels/{labelID}", spaces.SpaceTaskLabel())
	router.MethodFunc(http.MethodDelete, space+"/task-labels/{labelID}", spaces.SpaceTaskLabel())
	return router
}

func newTaskFixture(t *testing.T, label string) *taskFixture {
	t.Helper()
	f := &taskFixture{artifactFixture: artifactFixture{t: t, ctx: context.Background(), database: openPresenceTestDatabase(t)}}
	spaces, err := NewSpacesService(f.database, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	f.router = newTaskTestRouter(spaces)
	person := func(name string) artifactTestPerson {
		created, err := f.database.CreateUser(uniqueTestEmail(name), "password123")
		if err != nil {
			t.Fatal(err)
		}
		return artifactTestPerson{id: created.ID, token: newConversationTestBearerToken(t, f.database, created.ID), device: "dev_" + uuid.NewString()}
	}
	f.owner, f.member, f.helper, f.outsider = person("own"), person("mem"), person("help"), person("out")
	space, err := f.database.TestingCreateSpace(f.ctx, f.owner.id, "Tasks "+label)
	if err != nil {
		t.Fatal(err)
	}
	f.spaceID, f.tasks = space.ID, "/spaces/"+space.ID
	for _, joining := range []artifactTestPerson{f.member, f.helper} {
		var email string
		if err := f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(f.ctx, `SELECT email FROM users WHERE id=$1`, joining.id).Scan(&email)
		}); err != nil {
			t.Fatal(err)
		}
		invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.id, space.ID, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.RespondToSpaceInvite(f.ctx, joining.id, invite.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *taskFixture) giveTasksManage(to artifactTestPerson) {
	f.t.Helper()
	name, permissions := "Organizer", []string{"tasks.manage"}
	role, err := f.database.CreateSpaceRole(f.ctx, f.owner.id, f.spaceID, db.SpaceRoleInput{Name: &name, Permissions: &permissions})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.id, f.spaceID, to.id, []string{role.ID}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *taskFixture) project(from artifactTestPerson) taskTestProject {
	f.t.Helper()
	return artifactJSON[taskTestProject](f.t, f.call(from, http.MethodPost, f.tasks+"/projects",
		map[string]any{"name": "Website launch", "github_repo": "https://github.com/acme/website"}), http.StatusCreated)
}

func (f *taskFixture) task(from artifactTestPerson, projectID, title string) taskTestTask {
	f.t.Helper()
	return artifactJSON[taskTestTask](f.t, f.call(from, http.MethodPost, f.tasks+"/tasks",
		map[string]any{"project_id": projectID, "title": title}), http.StatusCreated)
}

func (f *taskFixture) detail(from artifactTestPerson, taskID string) taskTestDetail {
	f.t.Helper()
	return artifactJSON[taskTestDetail](f.t, f.call(from, http.MethodGet, f.tasks+"/tasks/"+taskID, nil), http.StatusOK)
}

func expectNoContent(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204: %s", response.Code, response.Body.String())
	}
}

func TestTaskRoutesMakeProjectsAndTasks(t *testing.T) {
	f := newTaskFixture(t, "make")
	if code := artifactCode(t, f.call(f.owner, http.MethodPost, f.tasks+"/projects", map[string]any{"github_repo": ""}),
		http.StatusBadRequest); code != "invalid_request" {
		t.Fatalf("a project with neither a repository nor a name = %q", code)
	}
	project := f.project(f.owner)
	if project.Key != "WEB" || project.GitHubRepo != "acme/website" || !project.CanManage {
		t.Fatalf("project = %#v", project)
	}
	listed := artifactJSON[struct {
		Projects []taskTestProject `json:"projects"`
	}](t, f.call(f.member, http.MethodGet, f.tasks+"/projects", nil), http.StatusOK).Projects
	if len(listed) != 1 || listed[0].ID != project.ID || listed[0].CanManage {
		t.Fatalf("the member's projects = %#v", listed)
	}

	first := f.task(f.member, project.ID, "Fix the menu")
	second := f.task(f.owner, project.ID, "Ship the pricing page")
	if first.Key != "WEB-1" || second.Key != "WEB-2" || first.Status != "todo" || first.Priority != "none" || !first.CanManage {
		t.Fatalf("tasks = %#v, %#v", first, second)
	}
	page := artifactJSON[struct {
		Tasks []taskTestTask `json:"tasks"`
	}](t, f.call(f.member, http.MethodGet, f.tasks+"/tasks?project="+project.ID, nil), http.StatusOK).Tasks
	if len(page) != 2 {
		t.Fatalf("open tasks = %#v", page)
	}
	if code := artifactCode(t, f.call(f.member, http.MethodGet, f.tasks+"/tasks?limit=0", nil), http.StatusBadRequest); code != "invalid_request" {
		t.Fatalf("a zero limit = %q", code)
	}

	stale := f.call(f.owner, http.MethodPatch, f.tasks+"/tasks/"+first.ID, map[string]any{"status": "done", "revision": first.Revision + 5})
	if code := artifactCode(t, stale, http.StatusConflict); code != "version_conflict" {
		t.Fatalf("a stale edit = %q", code)
	}
	done := artifactJSON[taskTestTask](t, f.call(f.owner, http.MethodPatch, f.tasks+"/tasks/"+first.ID,
		map[string]any{"status": "done", "priority": "high", "revision": first.Revision}), http.StatusOK)
	if done.Status != "done" || done.Priority != "high" || done.Revision <= first.Revision {
		t.Fatalf("after the edit = %#v", done)
	}
	closed := artifactJSON[struct {
		Tasks []taskTestTask `json:"tasks"`
	}](t, f.call(f.member, http.MethodGet, f.tasks+"/tasks?project="+project.ID+"&scope=closed", nil), http.StatusOK).Tasks
	if len(closed) != 1 || closed[0].ID != first.ID {
		t.Fatalf("closed tasks = %#v", closed)
	}

	label := artifactJSON[taskTestLabel](t, f.call(f.member, http.MethodPost, f.tasks+"/task-labels",
		map[string]any{"name": "Bug", "tone": 6}), http.StatusCreated)
	labeled := artifactJSON[taskTestTask](t, f.call(f.member, http.MethodPatch, f.tasks+"/tasks/"+second.ID,
		map[string]any{"label_ids": []string{label.ID}}), http.StatusOK)
	if len(labeled.LabelIDs) != 1 || labeled.LabelIDs[0] != label.ID {
		t.Fatalf("labels = %#v", labeled.LabelIDs)
	}
	subtask := artifactJSON[taskTestTask](t, f.call(f.member, http.MethodPost, f.tasks+"/tasks",
		map[string]any{"project_id": project.ID, "title": "Write the copy", "parent_task_id": second.ID}), http.StatusCreated)
	if detail := f.detail(f.owner, second.ID); len(detail.Subtasks) != 1 || detail.Subtasks[0].ID != subtask.ID {
		t.Fatalf("subtasks = %#v", detail.Subtasks)
	}
}

func TestTaskRoutesKeepOutsidersOut(t *testing.T) {
	f := newTaskFixture(t, "outsiders")
	project := f.project(f.owner)
	task := f.task(f.owner, project.ID, "Fix the menu")
	for _, request := range []struct{ method, target string }{
		{http.MethodGet, f.tasks + "/projects"},
		{http.MethodGet, f.tasks + "/tasks"},
		{http.MethodGet, f.tasks + "/tasks/" + task.ID},
		{http.MethodGet, f.tasks + "/task-labels"},
	} {
		if code := artifactCode(t, f.call(f.outsider, request.method, request.target, nil), http.StatusForbidden); code != "forbidden" {
			t.Fatalf("%s %s by an outsider = %q", request.method, request.target, code)
		}
	}
	writes := []struct {
		method, target string
		body           any
	}{
		{http.MethodPost, f.tasks + "/projects", map[string]any{"name": "Mine", "github_repo": "acme/mine"}},
		{http.MethodPost, f.tasks + "/tasks", map[string]any{"project_id": project.ID, "title": "Mine"}},
		{http.MethodPatch, f.tasks + "/tasks/" + task.ID, map[string]any{"title": "Mine"}},
		{http.MethodPost, f.tasks + "/tasks/" + task.ID + "/comments", map[string]any{"body": "Hello"}},
		{http.MethodPost, f.tasks + "/projects/" + project.ID + "/pull-requests", map[string]any{"pull_requests": []any{}}},
	}
	for _, request := range writes {
		if code := artifactCode(t, f.call(f.outsider, request.method, request.target, request.body), http.StatusForbidden); code != "forbidden" {
			t.Fatalf("%s %s by an outsider = %q", request.method, request.target, code)
		}
	}
	if detail := f.detail(f.owner, task.ID); detail.Task.Title != "Fix the menu" || len(detail.Comments) != 0 {
		t.Fatalf("an outsider changed the task: %#v", detail)
	}
}

func TestTaskRoutesLeaveOthersWorkToTasksManage(t *testing.T) {
	f := newTaskFixture(t, "manage")
	project := f.project(f.owner)
	mine := f.task(f.member, project.ID, "Fix the menu")
	theirs := f.task(f.helper, project.ID, "Ship the pricing page")

	comment := artifactJSON[taskTestComment](t, f.call(f.member, http.MethodPost, f.tasks+"/tasks/"+theirs.ID+"/comments",
		map[string]any{"body": "I'll take the copy."}), http.StatusCreated)
	if comment.AuthorUserID != f.member.id || !comment.CanEdit {
		t.Fatalf("comment = %#v", comment)
	}
	edited := artifactJSON[taskTestComment](t, f.call(f.member, http.MethodPatch, f.tasks+"/task-comments/"+comment.ID,
		map[string]any{"body": "I'll take the copy and the pictures."}), http.StatusOK)
	if edited.Body != "I'll take the copy and the pictures." {
		t.Fatalf("edited comment = %#v", edited)
	}
	if detail := f.detail(f.helper, theirs.ID); len(detail.Comments) != 1 || detail.Comments[0].CanEdit {
		t.Fatalf("the comments another member sees = %#v", detail.Comments)
	}
	label := artifactJSON[taskTestLabel](t, f.call(f.member, http.MethodPost, f.tasks+"/task-labels",
		map[string]any{"name": "Bug", "tone": 6}), http.StatusCreated)

	forbidden := []struct{ method, target string }{
		{http.MethodDelete, f.tasks + "/tasks/" + mine.ID},
		{http.MethodDelete, f.tasks + "/task-comments/" + comment.ID},
		{http.MethodDelete, f.tasks + "/task-labels/" + label.ID},
		{http.MethodDelete, f.tasks + "/projects/" + project.ID},
	}
	for _, request := range forbidden {
		if code := artifactCode(t, f.call(f.helper, request.method, request.target, nil), http.StatusForbidden); code != "forbidden" {
			t.Fatalf("%s %s without tasks.manage = %q", request.method, request.target, code)
		}
	}
	if detail := f.detail(f.helper, mine.ID); detail.Task.CanManage {
		t.Fatal("someone else's task says the helper can manage it")
	}

	f.giveTasksManage(f.helper)
	if detail := f.detail(f.helper, mine.ID); !detail.Task.CanManage {
		t.Fatal("tasks.manage didn't let the helper manage someone else's task")
	}
	for _, request := range forbidden[:3] {
		expectNoContent(t, f.call(f.helper, request.method, request.target, nil))
	}
	if code := artifactCode(t, f.call(f.owner, http.MethodGet, f.tasks+"/tasks/"+mine.ID, nil), http.StatusNotFound); code != "not_found" {
		t.Fatalf("a deleted task = %q", code)
	}
	if detail := f.detail(f.owner, theirs.ID); len(detail.Comments) != 0 {
		t.Fatalf("a deleted comment stayed: %#v", detail.Comments)
	}
	expectNoContent(t, f.call(f.helper, http.MethodDelete, f.tasks+"/projects/"+project.ID, nil))
}

func TestTaskRoutesFollowPullRequests(t *testing.T) {
	f := newTaskFixture(t, "pull-requests")
	project := f.project(f.owner)
	task := f.task(f.owner, project.ID, "Fix the menu")

	opened := map[string]any{"number": 144, "title": "Close the menu on navigation", "body": "Fixes WEB-1",
		"branch": "scout/web-1-menu", "author_login": "scout"}
	report := func(from artifactTestPerson, pullRequest map[string]any) int {
		t.Helper()
		return artifactJSON[map[string]int](t, f.call(from, http.MethodPost, f.tasks+"/projects/"+project.ID+"/pull-requests",
			map[string]any{"pull_requests": []any{pullRequest}}), http.StatusOK)["changed"]
	}
	if changed := report(f.member, opened); changed != 1 {
		t.Fatalf("reporting an open pull request changed %d tasks", changed)
	}
	if changed := report(f.helper, opened); changed != 0 {
		t.Fatalf("reporting it again changed %d tasks", changed)
	}
	moved := f.detail(f.owner, task.ID).Task
	if moved.Status != "in_progress" || len(moved.PullRequests) != 1 ||
		moved.PullRequests[0].URL != "https://github.com/acme/website/pull/144" || moved.PullRequests[0].State != "open" {
		t.Fatalf("after the pull request opened = %#v", moved)
	}
	merged := map[string]any{"merged": true, "closed": true, "merged_at": "2028-06-20T10:00:00Z"}
	for key, value := range opened {
		merged[key] = value
	}
	report(f.member, merged)
	if finished := f.detail(f.owner, task.ID).Task; finished.Status != "done" || finished.PullRequests[0].State != "merged" {
		t.Fatalf("after the pull request merged = %#v", finished)
	}

	other := f.task(f.member, project.ID, "Ship the pricing page")
	if code := artifactCode(t, f.call(f.member, http.MethodPost, f.tasks+"/tasks/"+other.ID+"/pull-requests",
		map[string]any{"url": "https://example.com/acme/website/pull/7"}), http.StatusBadRequest); code != "invalid_request" {
		t.Fatalf("a link that isn't a pull request = %q", code)
	}
	linked := artifactJSON[taskTestTask](t, f.call(f.member, http.MethodPost, f.tasks+"/tasks/"+other.ID+"/pull-requests",
		map[string]any{"url": "https://github.com/acme/website/pull/7", "title": "Pricing page"}), http.StatusOK)
	if len(linked.PullRequests) != 1 || linked.PullRequests[0].Number != 7 || linked.PullRequests[0].Repo != "acme/website" {
		t.Fatalf("linked pull requests = %#v", linked.PullRequests)
	}
}

func TestTaskRoutesLetAProjectStartWithoutARepository(t *testing.T) {
	f := newTaskFixture(t, "no-repo")
	project := artifactJSON[taskTestProject](t, f.call(f.owner, http.MethodPost, f.tasks+"/projects",
		map[string]any{"name": "Launch plan"}), http.StatusCreated)
	if project.Name != "Launch plan" || project.GitHubRepo != "" || project.Key != "LAU" {
		t.Fatalf("project = %#v", project)
	}
	pullRequests := map[string]any{"pull_requests": []any{map[string]any{"number": 3, "title": "Announcement", "body": "Fixes LAU-1"}}}
	if code := artifactCode(t, f.call(f.member, http.MethodPost, f.tasks+"/projects/"+project.ID+"/pull-requests", pullRequests),
		http.StatusBadRequest); code != "invalid_request" {
		t.Fatalf("pull requests reported for a project without a repository = %q", code)
	}
	linked := artifactJSON[taskTestProject](t, f.call(f.owner, http.MethodPatch, f.tasks+"/projects/"+project.ID,
		map[string]any{"github_repo": "https://github.com/acme/launch"}), http.StatusOK)
	if linked.GitHubRepo != "acme/launch" {
		t.Fatalf("project after setting its repository = %#v", linked)
	}
	if code := artifactCode(t, f.call(f.owner, http.MethodPatch, f.tasks+"/projects/"+project.ID,
		map[string]any{"github_repo": "acme/other"}), http.StatusBadRequest); code != "invalid_request" {
		t.Fatalf("changing a project's repository = %q", code)
	}
}
