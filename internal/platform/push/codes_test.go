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

var allowedKeys = []string{"v", "code", "route", "space", "channel", "thread", "title", "who", "at",
	"messages", "mentions", "needs_you", "finished", "conversation", "badge", "quiet", "assigned", "comments", "due", "task",
	"turn", "request", "ask"}

func fieldsFor(code Code) Fields {
	switch codeSpecs[code].place {
	case noPlace:
		return Fields{Who: "MacBook Pro"}
	case channelPlace:
		return Fields{Space: "spc_1", Channel: "chn_1", Who: "Ana", Title: "general"}
	}
	return Fields{Space: "spc_1", Channel: "chn_1", Thread: "thr_1", Title: "general", Who: "Ana"}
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
			if !slices.Contains([]string{db.PushKindAPNs, db.PushKindWebPush}, kind) {
				t.Errorf("%s goes to %q", code, kind)
			}
		}
		if !slices.Contains(notice.PushKinds(), db.PushKindWebPush) {
			t.Errorf("%s never reaches Android", code)
		}
	}
}

func TestNoMessageTurnOrFileFieldCanBeSet(t *testing.T) {
	// "turn" is the id of a run, so the phone can answer on the notice; what the run said never goes along.
	forbidden := []string{"text", "message", "body", "content", "file", "files", "path", "prompt", "output", "attachment", "items", "reply"}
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
		raw := `{"v":1,"code":"chat","route":"space/s/c/c/t/t","space":"s","channel":"c","thread":"t","at":1,` + extra + `}`
		if _, err := ParseNotice([]byte(raw)); err == nil {
			t.Errorf("a notice with %s was read", extra)
		}
	}
}

func TestNamesAreClippedAndPlacesChecked(t *testing.T) {
	long := strings.Repeat("ā", 300)
	notice, err := New(Chat, Fields{Space: "s", Channel: "c", Thread: "t", Title: long + "\n\tmore", Who: long})
	if err != nil {
		t.Fatal(err)
	}
	for name, pair := range map[string][2]any{"title": {notice.Title, 120}, "who": {notice.Who, 80}} {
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
		"security with a place":    {NewSignIn, Fields{Space: "s"}},
		"a chat without a channel": {Chat, Fields{Space: "s"}},
		"an id with a slash":       {Chat, Fields{Space: "s/x", Channel: "c", Thread: "t"}},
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

func TestTheLatestNoticeOfAChannelReplacesTheLast(t *testing.T) {
	first, _ := New(Chat, Fields{Space: "spc_1", Channel: "chn_1", Who: "Ana"})
	second, _ := New(Chat, Fields{Space: "spc_1", Channel: "chn_1", Who: "Ben"})
	other, _ := New(Chat, Fields{Space: "spc_1", Channel: "chn_2", Who: "Ana"})
	if first.PushCollapse() != second.PushCollapse() {
		t.Fatal("a channel's notices do not share a collapse key")
	}
	if first.PushCollapse() == other.PushCollapse() {
		t.Fatal("two channels share a collapse key")
	}
}
