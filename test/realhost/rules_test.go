package realhost

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// rules starts from what a page says by default and changes some of it.
func (w *world) rules(page string, own bool, change func(*agentrules.Rules)) json.RawMessage {
	w.Helper()
	found, ok := agentrules.FindPage(page)
	if !ok {
		w.Fatalf("no page %q", page)
	}
	rules := found.Defaults(own)
	change(&rules)
	raw, err := json.Marshal(rules)
	if err != nil {
		w.Fatal(err)
	}
	return raw
}

func open(rules *agentrules.Rules) {
	rules.Read, rules.ShareOutside, rules.ChangesPerHour = agentrules.Yes, agentrules.Yes, 0
	for group := range rules.Change {
		rules.Change[group] = agentrules.Yes
	}
}

// spaceRules changes a page's document in a Space, as a person does in Settings.
func (w *world) spaceRules(space, page string, change func(*agentrules.Rules)) {
	w.Helper()
	revision := w.one(`SELECT revision FROM space_permission_documents WHERE space_id=$1 AND page=$2`, space, page)
	w.ask(w.mac, http.MethodPatch, "/spaces/"+space+"/permission-documents/"+page, map[string]any{
		"revision": number(revision), "rules": w.rules(page, false, change)}, nil)
}

// ownRules changes the person's own document for a page, signed on their computer.
func (w *world) ownRules(page string, change func(*agentrules.Rules)) {
	w.Helper()
	revision := number(w.one(`SELECT revision FROM owner_permission_documents WHERE owner_user_id=$1 AND page=$2`, w.person.ID, page))
	raw := w.rules(page, true, change)
	payload, err := db.OwnDocumentPayload(page, revision+1, raw)
	if err != nil {
		w.Fatal(err)
	}
	w.ask(w.mac, http.MethodPut, "/me/permission-documents/"+page, map[string]any{"revision": revision, "rules": raw,
		"signature": w.mac.sign(w.T, security.DomainPermissions, payload, revision+1), "signed_by_device_id": w.mac.id}, nil)
}

func number(text string) int64 {
	var n int64
	_ = json.Unmarshal([]byte(text), &n)
	return n
}

// openAll lets agents do everything in the person's Space, so a test shows what its tools do.
func (w *world) openAll(space string) {
	w.Helper()
	for _, page := range []string{agentrules.Social, agentrules.Tasks, agentrules.Library} {
		w.spaceRules(space, page, open)
	}
}

type question struct {
	ID, Kind, BotID, RunID, Page, Rule, SpaceID, Place, Action, Summary, State string
	Details                                                                    string
}

func (w *world) questions(state string) []question {
	w.Helper()
	var out []question
	for _, r := range w.rows(`SELECT id,kind,bot_id,run_id,page,rule,space_id,place,action,summary,state,details_json
		FROM owner_bot_questions WHERE owner_user_id=$1 AND ($2='' OR state=$2) ORDER BY created_at,id`, w.person.ID, state) {
		out = append(out, question{r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7], r[8], r[9], r[10], r[11]})
	}
	return out
}

// asks waits for a question that waits for its owner.
func (w *world) asks(about string) question {
	w.Helper()
	var found question
	w.until("someone asks about "+about, func() bool {
		for _, q := range w.questions("pending") {
			if strings.Contains(q.Action+" "+q.Summary+" "+q.Details+" "+q.RunID+" "+q.BotID, about) {
				found = q
				return true
			}
		}
		return false
	})
	return found
}

// decide answers a question on one of the person's devices, signed by it.
func (w *world) decide(on *device, q question, decision string) {
	w.Helper()
	status, answer := w.tryDecide(on, q, decision)
	if status >= 300 {
		w.Fatalf("answering %q = %d %s", q.Summary, status, answer)
	}
}

func (w *world) tryDecide(on *device, q question, decision string) (int, []byte) {
	w.Helper()
	payload := db.CanonicalApprovalAnswerPayload(q.ID, decision)
	return w.send(on, http.MethodPost, "/me/bots/questions/"+q.ID+"/answer", map[string]any{
		"decision": decision, "device_id": on.id, "signed_payload": json.RawMessage(payload),
		"answer_signature": on.sign(w.T, security.DomainApprovalAnswer, payload, 1)})
}

// whoeverAsks answers every question the same way until the test ends, like a person who is there.
func (w *world) whoeverAsks(on *device, decision string) {
	w.answers(on, func(question) string { return decision })
}

func (w *world) answers(on *device, decide func(question) string) {
	stop := make(chan struct{})
	done := make(chan struct{})
	w.Cleanup(func() {
		close(stop)
		<-done
	})
	go func() {
		defer close(done)
		for {
			var all sync.WaitGroup
			for _, q := range w.questions("pending") {
				if decision := decide(q); decision != "" {
					all.Go(func() { _, _ = w.tryDecide(on, q, decision) })
				}
			}
			all.Wait()
			select {
			case <-stop:
				return
			case <-time.After(30 * time.Millisecond):
			}
		}
	}()
}
