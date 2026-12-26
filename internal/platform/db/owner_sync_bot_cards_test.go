package db

import "testing"

func TestTakingTheLastTeamOffACardRaisesPower(t *testing.T) {
	before := []byte(`{"allowed_projects":["/work/shop","team_web","team_ops"]}`)
	for next, raises := range map[string]bool{
		`{"allowed_projects":["/work/shop","team_web"]}`: false,
		`{"allowed_projects":["team_ops"]}`:              false,
		`{"allowed_projects":["/work/shop"]}`:            true,
		`{"allowed_projects":[]}`:                        true,
		`{"allowed_projects":null}`:                      true,
		`{}`:                                             true,
		`{"allowed_projects":["team_web","team_other"]}`: true,
	} {
		if got := cardJSONRaisesPower(before, []byte(next)); got != raises {
			t.Errorf("%s raises power: %v, want %v", next, got, raises)
		}
	}
	if cardJSONRaisesPower([]byte(`{"allowed_projects":["/work/shop"]}`), []byte(`{"allowed_projects":[]}`)) {
		t.Error("giving up a folder raised power")
	}
}
