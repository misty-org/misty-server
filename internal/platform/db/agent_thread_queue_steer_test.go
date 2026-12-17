package db

import (
	"encoding/json"
	"testing"
)

func TestQueueSteerPlainPromptAndPinRevision(t *testing.T) {
	for _, raw := range []string{`{"v":1,"text":"hello"}`, `{"text":"a < b","v":1}`} {
		if !steerablePrompt(json.RawMessage(raw)) {
			t.Errorf("refused plain prompt %s", raw)
		}
	}
	for _, raw := range []string{
		`null`, `{}`, `{"v":2,"text":"hello"}`, `{"v":1,"text":" "}`, `{"v":1,"text":" /goal hidden"}`,
		`{"v":1,"text":"hello","workflow_timeout_ms":1000}`, `{"v":1,"text":"task","coreTask":{}}`,
		`{"v":1,"text":"hello","attachments":[]}`, `{"v":1,"text":"hello","extra":null}`,
	} {
		if steerablePrompt(json.RawMessage(raw)) {
			t.Errorf("accepted structured or invalid prompt %s", raw)
		}
	}
	e := AgentQueueEntry{ThreadID: "thread", ID: "id", Pinned: true}
	body := []byte("sealed")
	rev := e.revision(body)
	e.Pinned = false
	if e.revision(body) == rev {
		t.Fatal("dropping the self pin must invalidate its reviewed revision")
	}
}
