package db

import (
	"encoding/json"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestSpaceProjectWorkflowsShareSanitizedDefinitionsOnly(t *testing.T) {
	f := newRolesFixture(t, "project-workflows")
	home := f.home(t)
	private := true
	secretTeam, err := f.makeTeam(t, f.crew, SpaceTeamInput{Name: words("Secret"), Private: &private})
	if err != nil {
		t.Fatal(err)
	}
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{
		Name: words("Launch"), TeamIDs: &[]string{home.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	hiddenProject, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{
		Name: words("PrivateOps"), TeamIDs: &[]string{secretTeam.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	rawBad := json.RawMessage(`{"blocks":{"b1":{"values":{"api_key":"sk-live-secret"}}}}`)
	if _, err := f.database.CreateSpaceProjectWorkflow(f.ctx, f.crew.ID, f.space.ID, project.ID, SpaceProjectWorkflowInput{
		Name:           words("Leaks key"),
		DefinitionJSON: &rawBad,
	}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("workflow definition with raw api_key was accepted: %v", err)
	}

	def := json.RawMessage(`{"blocks":{"b1":{"type":"schedule","values":{"cron":"0 9 * * 1"}}},"edges":[],"variables":[],"requiredSecrets":["GITHUB_TOKEN"],"requiredAccounts":["github_v3"]}`)
	created, err := f.database.CreateSpaceProjectWorkflow(f.ctx, f.crew.ID, f.space.ID, project.ID, SpaceProjectWorkflowInput{
		Name:           words("Release notes"),
		Description:    words("Draft weekly release notes locally"),
		DefinitionJSON: &def,
	})
	if err != nil || created.Name != "Release notes" || created.Revision != 1 {
		t.Fatalf("CreateSpaceProjectWorkflow() = %#v, %v", created, err)
	}

	// Teammate in the same Space can read and edit the shared definition, but cannot see a private-team project's workflows.
	listed, err := f.database.SpaceProjectWorkflows(f.ctx, f.rest.ID, f.space.ID, project.ID)
	if err != nil || len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("SpaceProjectWorkflows() = %#v, %v", listed, err)
	}
	if _, err := f.database.SpaceProjectWorkflows(f.ctx, f.rest.ID, f.space.ID, hiddenProject.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("non-member saw private-team project workflows: %v", err)
	}

	updatedDef := json.RawMessage(`{"blocks":{"b1":{"type":"schedule","values":{"cron":"0 10 * * 5"}}},"edges":[],"variables":[],"requiredSecrets":["GITHUB_TOKEN"],"requiredAccounts":["github_v3"]}`)
	updated, err := f.database.UpdateSpaceProjectWorkflow(f.ctx, f.rest.ID, f.space.ID, project.ID, created.ID, SpaceProjectWorkflowInput{
		Name:           words("Friday release notes"),
		DefinitionJSON: &updatedDef,
		Revision:       created.Revision,
	})
	if err != nil || updated.Name != "Friday release notes" || updated.Revision != 2 || updated.UpdatedByUserID != f.rest.ID {
		t.Fatalf("UpdateSpaceProjectWorkflow() = %#v, %v", updated, err)
	}
	// Stale revision is rejected.
	if _, err := f.database.UpdateSpaceProjectWorkflow(f.ctx, f.crew.ID, f.space.ID, project.ID, created.ID, SpaceProjectWorkflowInput{
		Name:     words("Stale"),
		Revision: 1,
	}); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("stale revision update was allowed: %v", err)
	}
	// Non-creator non-manager cannot delete; owner/creator can.
	if err := f.database.DeleteSpaceProjectWorkflow(f.ctx, f.rest.ID, f.space.ID, project.ID, created.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("regular member deleted someone else's workflow: %v", err)
	}
	if err := f.database.DeleteSpaceProjectWorkflow(f.ctx, f.crew.ID, f.space.ID, project.ID, created.ID); err != nil {
		t.Fatalf("creator couldn't delete workflow: %v", err)
	}
}
