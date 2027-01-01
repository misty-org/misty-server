package permit_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"testing"

	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/spaces"
)

// The numbers are those of the table in the design. 33 is for what the table leaves out. The app runs the same file.
type sharedCases struct {
	Rights map[permit.Group][]string `json:"rights"`
	Narrow []struct {
		Name  string       `json:"name"`
		Above permit.Given `json:"above"`
		Asked permit.Given `json:"asked"`
		Want  permit.Given `json:"want"`
	} `json:"narrow"`
	Cases []struct {
		N       int           `json:"n"`
		Name    string        `json:"name"`
		Permit  permit.Permit `json:"permit"`
		Facts   *permit.Facts `json:"facts"`
		Rules   []permit.Rule `json:"rules"`
		Call    permit.Call   `json:"call"`
		Arrives *struct {
			Change permit.RulesChange `json:"change"`
			Signed bool               `json:"signed"`
		} `json:"arrives"`
		// Guard is what the guard has to say after this yes. There is no guard here yet, so nothing tests it.
		Guard json.RawMessage `json:"guard"`
		Want  permit.Verdict  `json:"want"`
	} `json:"cases"`
}

func load(t *testing.T) sharedCases {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared sharedCases
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&shared); err != nil {
		t.Fatal(err)
	}
	return shared
}

func TestSharedCases(t *testing.T) {
	seen := map[int]bool{}
	for _, c := range load(t).Cases {
		seen[c.N] = true
		t.Run(fmt.Sprintf("%d %s", c.N, c.Name), func(t *testing.T) {
			rules := c.Rules
			if c.Arrives != nil {
				rules = permit.Accept(rules, c.Arrives.Change, c.Arrives.Signed)
			}
			if got := permit.Decide(c.Permit, c.Facts, rules, c.Call); got != c.Want {
				t.Errorf("got %+v, want %+v", got, c.Want)
			}
		})
	}
	for n := 1; n <= 32; n++ {
		if !seen[n] {
			t.Errorf("case %d is missing", n)
		}
	}
}

func TestARunGetsWhatTheOneAboveItHasAtMost(t *testing.T) {
	plain := func(given permit.Given) string {
		said, err := json.Marshal(given)
		if err != nil {
			t.Fatal(err)
		}
		return string(said)
	}
	for _, c := range load(t).Narrow {
		if got, want := plain(permit.Narrow(c.Above, c.Asked)), plain(c.Want); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", c.Name, got, want)
		}
	}
}

func TestBothSidesKnowTheSameRights(t *testing.T) {
	known := permit.Rights()
	listed := map[string]permit.Group{}
	for group, names := range load(t).Rights {
		for _, name := range names {
			listed[name] = group
		}
	}
	if !maps.Equal(known, listed) {
		t.Errorf("rights.go and cases.json differ:\n%v\n%v", known, listed)
	}
	for _, name := range spaces.AllPermissions() {
		if known[name] == "" {
			t.Errorf("%s is missing", name)
		}
	}
}
