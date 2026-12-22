package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestSpaceTaskExecutionSanitizedReadAndOwnershipBoundary(t *testing.T) {
	f := newSpaceRouteFixture(t)
	service := &SpacesService{database: f.database}
	f.router.Get("/spaces/{spaceID}/tasks/{taskID}/executions", service.GuardTaskContent("task", "taskID", service.SpaceTaskExecutions()))
	f.router.Post("/spaces/{spaceID}/tasks/{taskID}/executions", service.GuardTaskContent("task", "taskID", service.SpaceTaskExecutions()))
	f.router.Patch("/spaces/{spaceID}/tasks/{taskID}/executions/{executionID}", service.GuardTaskContent("task", "taskID", service.SpaceTaskExecution()))

	alex := f.owner
	sam := f.member
	outsider := f.stranger

	projName := "Release"
	projKey := "REL"
	project, err := f.database.CreateSpaceProject(t.Context(), alex, f.space.ID, db.SpaceProjectInput{
		Name: &projName,
		Key:  &projKey,
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := f.database.AddProjectMember(t.Context(), alex, f.space.ID, project.ID, sam, db.ProjectRoleMember); err != nil {
		t.Fatalf("add sam to project: %v", err)
	}
	taskTitle := "Ship live collaboration"
	task, err := f.database.CreateSpaceTask(t.Context(), alex, f.space.ID, db.SpaceTaskInput{
		ProjectID: &project.ID,
		Title:     &taskTitle,
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	basePath := "/spaces/" + f.space.ID + "/tasks/" + task.ID + "/executions"

	// 1. Alex creates a Space task execution with agent_display_name, status, and raw progress_summary containing local paths.
	rawSummary := "Updated /Users/alex/private-repo/src/secret.go and C:\\Users\\alex\\keys\\token.pem\nDrafting release notes."
	createRec := f.do(alex, http.MethodPost, basePath, map[string]any{
		"id":                 "exec-alex-1",
		"agent_id":           "agent-alex",
		"agent_display_name": "Alex Release Agent",
		"status":             "running",
		"progress_summary":   rawSummary,
		"completion_policy":  "human_review",
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created for Alex, got %d: %s", createRec.Code, createRec.Body.String())
	}

	var createdResp struct {
		Execution db.SpaceTaskExecution `json:"execution"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createdResp.Execution.AgentDisplayName != "Alex Release Agent" {
		t.Fatalf("unexpected agent_display_name: %q", createdResp.Execution.AgentDisplayName)
	}
	if createdResp.Execution.Status != "running" {
		t.Fatalf("unexpected status: %q", createdResp.Execution.Status)
	}
	if strings.Contains(createdResp.Execution.ProgressSummary, "/Users/alex") ||
		strings.Contains(createdResp.Execution.ProgressSummary, "C:\\Users\\alex") ||
		strings.Contains(createdResp.Execution.ProgressSummary, "\n") {
		t.Fatalf("expected progress_summary to be sanitized, got %q", createdResp.Execution.ProgressSummary)
	}
	if !strings.Contains(createdResp.Execution.ProgressSummary, "[local-path]") {
		t.Fatalf("expected [local-path] placeholder in sanitized summary, got %q", createdResp.Execution.ProgressSummary)
	}

	// 2. Sam (same Space) can read ONLY sanitized execution fields.
	samListRec := f.do(sam, http.MethodGet, basePath, nil)
	if samListRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for Sam reading executions, got %d: %s", samListRec.Code, samListRec.Body.String())
	}

	var listPayload struct {
		Executions []map[string]any `json:"executions"`
	}
	if err := json.Unmarshal(samListRec.Body.Bytes(), &listPayload); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listPayload.Executions) != 1 {
		t.Fatalf("expected 1 execution for Sam, got %d", len(listPayload.Executions))
	}
	allowedFields := map[string]bool{
		"id":                 true,
		"space_id":           true,
		"task_id":            true,
		"owner_user_id":      true,
		"agent_id":           true,
		"agent_display_name": true,
		"status":             true,
		"progress_summary":   true,
		"completion_policy":  true,
		"created_at":         true,
		"updated_at":         true,
	}
	item := listPayload.Executions[0]
	for field := range item {
		if !allowedFields[field] {
			t.Fatalf("unexpected unsanitized/extra field %q exposed to Space member", field)
		}
	}
	if item["agent_display_name"] != "Alex Release Agent" {
		t.Fatalf("unexpected agent_display_name for Sam: %v", item["agent_display_name"])
	}
	if item["status"] != "running" {
		t.Fatalf("unexpected status for Sam: %v", item["status"])
	}
	summaryStr, _ := item["progress_summary"].(string)
	if strings.Contains(summaryStr, "/Users/alex") || strings.Contains(summaryStr, "C:\\Users\\alex") {
		t.Fatalf("local path leaked to Sam: %q", summaryStr)
	}

	// 3. Sam gets 403 Forbidden attempting to PATCH Alex's execution.
	execPath := basePath + "/exec-alex-1"
	samPatchRec := f.do(sam, http.MethodPatch, execPath, map[string]any{
		"status":           "canceled",
		"progress_summary": "Sam tried to hijack Alex's run",
	})
	if samPatchRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for Sam patching Alex's execution, got %d: %s", samPatchRec.Code, samPatchRec.Body.String())
	}

	// 4. Alex can PATCH Alex's own execution and updated progress_summary is also sanitized.
	alexPatchRec := f.do(alex, http.MethodPatch, execPath, map[string]any{
		"status":           "completed",
		"progress_summary": "Published from /private/var/folders/alex/build.log",
	})
	if alexPatchRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for Alex patching own execution, got %d: %s", alexPatchRec.Code, alexPatchRec.Body.String())
	}
	var patchedResp struct {
		Execution db.SpaceTaskExecution `json:"execution"`
	}
	if err := json.Unmarshal(alexPatchRec.Body.Bytes(), &patchedResp); err != nil {
		t.Fatalf("decode patch response: %v", err)
	}
	if patchedResp.Execution.Status != "completed" {
		t.Fatalf("expected completed status, got %q", patchedResp.Execution.Status)
	}
	if strings.Contains(patchedResp.Execution.ProgressSummary, "/private/var") {
		t.Fatalf("expected patched summary to strip local path, got %q", patchedResp.Execution.ProgressSummary)
	}

	// 5. Outsider (non-member) is denied both reads and writes (403/404).
	assertDenied := func(label string, code int) {
		t.Helper()
		if code != http.StatusForbidden && code != http.StatusNotFound {
			t.Fatalf("expected 403 or 404 for outsider %s, got %d", label, code)
		}
	}
	assertDenied("GET", f.do(outsider, http.MethodGet, basePath, nil).Code)
	assertDenied("POST", f.do(outsider, http.MethodPost, basePath, map[string]any{
		"id":                 "exec-outsider-1",
		"agent_display_name": "Intruder",
		"status":             "running",
		"progress_summary":   "Attempting unauthorized create",
	}).Code)
	assertDenied("PATCH", f.do(outsider, http.MethodPatch, execPath, map[string]any{
		"status":           "canceled",
		"progress_summary": "Attempting unauthorized patch",
	}).Code)
}
