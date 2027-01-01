package db

import (
	"encoding/json"
	"testing"
)

func TestWhatACommandOfMistyReadDecidesWhatIsRemembered(t *testing.T) {
	for _, step := range []struct {
		item             string
		private, outside bool
	}{
		{`{"type":"tool","server":"misty","name":"misty","input":{"run":"open example.com"}}`, false, true},
		{`{"type":"tool","name":"mcp__misty__misty","input":{"run":"recall x && misty library open plan"}}`, true, false},
		{`{"type":"tool","server":"misty","name":"misty","input":{"run":"recall x"}}`, false, false},
		{`{"type":"tool","server":"misty","name":"misty","input":{"run":"help teams"}}`, false, false},
		{`{"type":"tool","server":"misty","name":"misty"}`, true, true},
		{`{"type":"command","command":"/bin/zsh -lc 'cd /x && misty spaces messages-read general'"}`, true, false},
		{`{"type":"command","command":"misty search ramen | head"}`, false, true},
		{`{"type":"command","command":"misty \"$what\""}`, true, true},
		{`{"type":"command","command":"cd misty && ls"}`, false, false},
		{`{"type":"command","command":"misty dev server up"}`, false, false},
	} {
		document := `{"run":{"prompt":"a"},"events":[{"kind":"item","payload":{"item":` + step.item + `}}]}`
		if !json.Valid([]byte(document)) {
			t.Fatalf("%s isn't JSON", document)
		}
		turn := readSavedTurn([]byte(document), nil, false)
		if turn.Private != step.private || turn.Outside != step.outside {
			t.Errorf("%s: private %v, outside %v", step.item, turn.Private, turn.Outside)
		}
	}
}
