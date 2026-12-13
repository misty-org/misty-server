package push

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/platform/db"
)

var allowedKeys = []string{"v", "code", "route", "space", "channel", "thread", "agent", "title", "who", "doing", "at"}

func fieldsFor(code Code) Fields {
	switch codeSpecs[code].place {
	case noPlace:
		return Fields{Who: "MacBook Pro"}
	case channelPlace:
		return Fields{Space: "spc_1", Channel: "chn_1", Who: "Ana", Title: "general"}
	}
	return Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Agent: "Scout", Title: "Pricing audit", Who: "Ana", Doing: "Reading files"}
}

func TestEveryCodeCarriesOnlyTheFixedKeys(t *testing.T) {
	if len(Codes) != len(codeSpecs) {
		t.Fatalf("%d codes listed, %d specified", len(Codes), len(codeSpecs))
	}
	for _, code := range Codes {
		notice, err := New(code, fieldsFor(code))
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		raw, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]any
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatal(err)
		}
		for key := range keys {
			if !slices.Contains(allowedKeys, key) {
				t.Errorf("%s carries %q", code, key)
			}
		}
		if keys["v"] != float64(1) || keys["code"] != string(code) {
			t.Errorf("%s: %s", code, raw)
		}
		parsed, err := ParseNotice(raw)
		if err != nil || parsed != notice {
			t.Errorf("%s does not read back: %v", code, err)
		}
		if notice.PushCode() != string(code) || len(notice.PushKinds()) == 0 || notice.PushExpiry() <= 0 || notice.PushCollapse() == "" {
			t.Errorf("%s has no delivery", code)
		}
		for _, kind := range notice.PushKinds() {
			if !slices.Contains([]string{db.PushKindAPNs, db.PushKindAPNsStart, db.PushKindAPNsActivity, db.PushKindWebPush}, kind) {
				t.Errorf("%s goes to %q", code, kind)
			}
		}
		if !slices.Contains(notice.PushKinds(), db.PushKindWebPush) {
			t.Errorf("%s never reaches Android", code)
		}
	}
}

func TestNoMessageTurnOrFileFieldCanBeSet(t *testing.T) {
	forbidden := []string{"text", "message", "body", "content", "turn", "file", "files", "path", "prompt", "output", "attachment", "items", "reply"}
	for _, typ := range []reflect.Type{reflect.TypeOf(Notice{}), reflect.TypeOf(Fields{})} {
		for index := range typ.NumField() {
			field := typ.Field(index)
			name := strings.ToLower(field.Name)
			tag := strings.Split(field.Tag.Get("json"), ",")[0]
			if tag != "" && !slices.Contains(allowedKeys, tag) {
				t.Errorf("%s.%s is serialized as %q", typ.Name(), field.Name, tag)
			}
			for _, word := range forbidden {
				if name == word || tag == word {
					t.Errorf("%s.%s can carry content", typ.Name(), field.Name)
				}
			}
		}
	}
	if reflect.TypeOf(Notice{}).NumField() != len(allowedKeys) {
		t.Fatalf("Notice has %d fields, the contract %d", reflect.TypeOf(Notice{}).NumField(), len(allowedKeys))
	}
	for _, extra := range []string{`"text":"hello"`, `"message":"hi"`, `"body":"x"`, `"files":[]`} {
		raw := `{"v":1,"code":"turn.waiting","route":"space/s/c/c/t/t","space":"s","channel":"c","thread":"t","at":1,` + extra + `}`
		if _, err := ParseNotice([]byte(raw)); err == nil {
			t.Errorf("a notice with %s was read", extra)
		}
	}
}

func TestNamesAreClippedAndPlacesChecked(t *testing.T) {
	long := strings.Repeat("ā", 300)
	notice, err := New(TurnWaiting, Fields{Space: "s", Channel: "c", Thread: "t", Agent: long, Title: long + "\n\tmore", Who: long, Doing: long})
	if err != nil {
		t.Fatal(err)
	}
	for name, pair := range map[string][2]any{"agent": {notice.Agent, 80}, "title": {notice.Title, 120}, "who": {notice.Who, 80}, "doing": {notice.Doing, 120}} {
		if utf8.RuneCountInString(pair[0].(string)) != pair[1].(int) {
			t.Errorf("%s is %d runes", name, utf8.RuneCountInString(pair[0].(string)))
		}
	}
	if strings.ContainsAny(notice.Title, "\n\t") {
		t.Fatal("a title kept its line breaks")
	}
	if notice.Route != "space/s/c/c/t/t" {
		t.Fatalf("route %q", notice.Route)
	}
	for name, c := range map[string]struct {
		code   Code
		fields Fields
	}{
		"turn without a thread":    {TurnWaiting, Fields{Space: "s", Channel: "c"}},
		"security with a place":    {NewSignIn, Fields{Space: "s"}},
		"mention without channel":  {Mention, Fields{Space: "s"}},
		"an id with a slash":       {TurnRunning, Fields{Space: "s/x", Channel: "c", Thread: "t"}},
		"a thread with no channel": {Sync, Fields{Space: "s", Thread: "t"}},
		"an unknown code":          {Code("turn.text"), Fields{Space: "s", Channel: "c", Thread: "t"}},
	} {
		if _, err := New(c.code, c.fields); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	security, _ := New(NewSignIn, Fields{Who: "Pixel 10", At: time.Unix(1, 0)})
	if security.Route != "" || security.PushCollapse() != "security.new_sign_in" {
		t.Fatalf("security %+v", security)
	}
}

func TestTheLatestStateOfAThreadReplacesTheLast(t *testing.T) {
	running, _ := New(TurnRunning, fieldsFor(TurnRunning))
	waiting, _ := New(TurnWaiting, fieldsFor(TurnWaiting))
	finished, _ := New(TurnFinished, fieldsFor(TurnFinished))
	if running.PushCollapse() != waiting.PushCollapse() || waiting.PushCollapse() != finished.PushCollapse() {
		t.Fatal("a thread's turn states do not share a collapse key")
	}
	other, _ := New(TurnWaiting, Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_2"})
	if other.PushCollapse() == waiting.PushCollapse() {
		t.Fatal("two threads share a collapse key")
	}
	if !slices.Contains(running.PushKinds(), db.PushKindAPNsStart) || slices.Contains(waiting.PushKinds(), db.PushKindAPNsStart) ||
		slices.Contains(running.PushKinds(), db.PushKindAPNs) {
		t.Fatal("only a running turn starts a Live Activity, and it raises no alert")
	}
}
