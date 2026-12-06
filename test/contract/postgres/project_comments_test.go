package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func sealedComment(epoch byte, body string) []byte {
	return append(append([]byte("MSC1"), 0, 0, 0, 0, 0, 0, 0, epoch), body...)
}

func TestBranchCommentsAreSealedAndOnlyForTheProjectsMembers(t *testing.T) {
	f := newRolesFixture(t, "branch-comments")
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Review")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	branch := f.crew.Username + "/login"
	if _, err := f.database.AddBranchComment(f.ctx, f.rest.ID, project.ID, branch, nil, []byte("plain words on line 4")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unsealed comment was kept: %v", err)
	}
	if _, err := f.database.AddBranchComment(f.ctx, f.rest.ID, project.ID, "not a branch", nil, sealedComment(0, "x")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a comment on a bad branch name was kept: %v", err)
	}
	if _, err := f.database.AddBranchComment(f.ctx, f.owner.ID, project.ID, branch, nil, sealedComment(0, "x")); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project commented: %v", err)
	}
	first, err := f.database.AddBranchComment(f.ctx, f.rest.ID, project.ID, branch, nil, sealedComment(0, "why"))
	if err != nil || first.ID == 0 || first.AuthorUserID != f.rest.ID {
		t.Fatalf("AddBranchComment() = %#v, %v", first, err)
	}
	reply, err := f.database.AddBranchComment(f.ctx, f.crew.ID, project.ID, branch, &first.ID, sealedComment(0, "because"))
	if err != nil || reply.ReplyTo == nil || *reply.ReplyTo != first.ID {
		t.Fatalf("a reply = %#v, %v", reply, err)
	}
	if _, err := f.database.AddBranchComment(f.ctx, f.crew.ID, project.ID, branch, &reply.ID, sealedComment(0, "deeper")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a reply to a reply was kept: %v", err)
	}
	if _, err := f.database.AddBranchComment(f.ctx, f.crew.ID, project.ID, f.rest.Username+"/other", &first.ID, sealedComment(0, "moved")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a reply moved its thread to another branch: %v", err)
	}
	comments, err := f.database.BranchComments(f.ctx, f.crew.ID, project.ID, branch)
	if err != nil || len(comments) != 2 || string(comments[1].Sealed) != string(sealedComment(0, "because")) {
		t.Fatalf("BranchComments() = %#v, %v", comments, err)
	}
	if others, err := f.database.BranchComments(f.ctx, f.crew.ID, project.ID, f.rest.Username+"/other"); err != nil || len(others) != 0 {
		t.Fatalf("another branch's comments = %#v, %v", others, err)
	}
	if _, err := f.database.BranchComments(f.ctx, f.owner.ID, project.ID, branch); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project read its comments: %v", err)
	}
	if err := f.database.DeleteBranchComment(f.ctx, f.crew.ID, project.ID, first.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone deleted another member's comment: %v", err)
	}
	if err := f.database.DeleteBranchComment(f.ctx, f.rest.ID, project.ID, first.ID); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("a comment with replies was deleted from under them: %v", err)
	}
	if err := f.database.DeleteBranchComment(f.ctx, f.crew.ID, project.ID, reply.ID); err != nil {
		t.Fatalf("an author couldn't delete their own reply: %v", err)
	}
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddBranchComment(f.ctx, f.crew.ID, project.ID, branch, nil, sealedComment(0, "old key")); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a comment under the removed member's key was kept: %v", err)
	}
	if _, err := f.database.BranchComments(f.ctx, f.rest.ID, project.ID, branch); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a removed member still reads the comments: %v", err)
	}
}

func TestOnlyAProjectAdminLinksAMirrorAndOnlyByItsAddress(t *testing.T) {
	f := newRolesFixture(t, "project-mirror")
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Mirror")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	if _, err := f.database.SetProjectMirror(f.ctx, f.rest.ID, f.space.ID, project.ID, "https://github.com/acme/app.git"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin linked a mirror: %v", err)
	}
	for _, bad := range []string{
		"http://github.com/acme/app.git",
		"https://token:x-oauth@github.com/acme/app.git",
		"https://github.com/acme/app.git?token=1",
		"git@github.com:acme/app.git",
		"https://github.com",
		"file:///etc",
	} {
		if _, err := f.database.SetProjectMirror(f.ctx, f.crew.ID, f.space.ID, project.ID, bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("%q was kept as a mirror: %v", bad, err)
		}
	}
	rules, err := f.database.SetProjectMirror(f.ctx, f.crew.ID, f.space.ID, project.ID, " https://github.com/acme/app.git ")
	if err != nil || rules.MirrorURL != "https://github.com/acme/app.git" {
		t.Fatalf("SetProjectMirror() = %#v, %v", rules, err)
	}
	if read, err := f.database.ProjectRules(f.ctx, f.rest.ID, f.space.ID, project.ID); err != nil || read.MirrorURL != rules.MirrorURL {
		t.Fatalf("a member's view of the mirror = %#v, %v", read, err)
	}
	changed, err := f.database.SetProjectRules(f.ctx, f.crew.ID, f.space.ID, project.ID, ProjectRules{ApprovalsRequired: 1, Revision: rules.Revision})
	if err != nil || changed.MirrorURL != rules.MirrorURL {
		t.Fatalf("changing the rules dropped the mirror: %#v, %v", changed, err)
	}
	if cleared, err := f.database.SetProjectMirror(f.ctx, f.crew.ID, f.space.ID, project.ID, ""); err != nil || cleared.MirrorURL != "" {
		t.Fatalf("unlinking the mirror = %#v, %v", cleared, err)
	}
}
