package api

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// Saving a file takes three requests: the bytes, that they are there, and what is made of them.
func TestOneYesSavesAFile(t *testing.T) {
	f := newKeyedFixture(t)
	space := "/v1/spaces/" + f.space.ID
	for _, path := range []string{"/artifacts/uploads", "/artifacts/uploads/{uploadID}/complete", "/artifacts", "/artifacts/{artifactID}/versions",
		"/library/uploads", "/library/uploads/{uploadID}/finalize", "/tasks/{taskID}/attachments"} {
		f.router.With(RunPassMiddleware(f.database)).Post("/v1/spaces/{spaceID}"+path, f.ServeHTTP)
	}
	library := func(rules string) {
		t.Helper()
		f.rulesOf(agentrules.Library, rules)
		if _, err := f.database.RunPagePermit(t.Context(), f.run.Run, f.space.ID, agentrules.Library); err != nil {
			t.Fatal(err)
		}
	}
	yes := func(action, rule string) string {
		t.Helper()
		question, err := f.database.CreateBotQuestion(t.Context(), f.user.ID, db.CreateBotQuestionInput{RunID: f.run.Run.ID, Action: action, Rule: rule, Summary: "May I?", SpaceID: f.space.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.Conn.Exec(`UPDATE owner_bot_questions SET state='allowed_once',answer_signature='signed',answered_at=now() WHERE id=$1`, question.ID); err != nil {
			t.Fatal(err)
		}
		return question.ID
	}
	save := func(what, approval string, paths ...string) {
		t.Helper()
		for _, path := range paths {
			f.want(what+": "+path+" without the yes", f.do(keyedAsk{title: "File", path: space + path}), http.StatusForbidden, "approval_required")
			f.want(what+": "+path, f.do(keyedAsk{title: "File", path: space + path, approval: approval}), http.StatusCreated, "")
		}
		f.want(what+": again with the used yes", f.do(keyedAsk{title: "File", path: space + paths[0], approval: approval}), http.StatusForbidden, "approval_required")
	}
	changes := func() int { return f.count(`SELECT count(*) FROM owner_run_changes`) }

	library(`{"change":{"create":"ask","edit":"ask"}}`)
	save("a new file", yes("library.save", ""), "/artifacts/uploads", "/artifacts/uploads/u1/complete", "/artifacts")
	save("a new version", yes("library.save", "edit"), "/artifacts/uploads?artifact_id=a1", "/artifacts/uploads/u1/complete?artifact_id=a1", "/artifacts/a1/versions")
	if n := changes(); n != 2 {
		t.Fatalf("two files counted as %d changes", n)
	}
	// A yes for one thing is none for the other.
	f.want("a yes for editing", f.do(keyedAsk{path: space + "/artifacts/uploads", approval: yes("library.save", "edit")}), http.StatusForbidden, "approval_required")

	// Who may change files but make none can still save what they changed, and nothing else.
	library(`{"change":{"create":"no","edit":"yes"}}`)
	for _, path := range []string{"/artifacts/uploads?artifact_id=a1", "/artifacts/uploads/u1/complete?artifact_id=a1", "/artifacts/a1/versions"} {
		f.want(path, f.do(keyedAsk{title: "Edited", path: space + path}), http.StatusCreated, "")
	}
	for _, path := range []string{"/artifacts/uploads", "/artifacts/uploads/u1/complete", "/artifacts", "/artifacts?artifact_id=a1"} {
		f.want(path, f.do(keyedAsk{title: "Made", path: space + path}), http.StatusForbidden, "document_refused")
	}

	f.rules(`{"change":{"edit":"ask"}}`)
	f.read(f.run.Run)
	save("an attachment", yes("teams.task_attach", ""), "/library/uploads?task_id=t1", "/library/uploads/u1/finalize?task_id=t1", "/tasks/t1/attachments")
}
