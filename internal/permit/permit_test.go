package permit_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/spaces"
)

// The numbers are those of the table in the design. 33 is for what the table leaves out. The app runs the same file.
type sharedCases struct {
	Rights map[permit.Group][]string `json:"rights"`
	Cases  []struct {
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

// What people may do in a channel stays as it is today, whatever the channel's rules are.
func TestPeopleKeepTheirChannelRights(t *testing.T) {
	rights := slices.DeleteFunc(spaces.AllPermissions(), func(right string) bool { return !spaces.IsChannelPermission(right) })
	random := rand.New(rand.NewPCG(1, 2))
	some := func() []string {
		return slices.DeleteFunc(slices.Clone(rights), func(string) bool { return random.IntN(3) > 0 })
	}
	answers := func(allow, deny []string) permit.Rules {
		out := permit.Rules{Rights: map[string]permit.Answer{}}
		for _, right := range deny {
			out.Rights[right] = permit.No
		}
		for _, right := range allow {
			out.Rights[right] = permit.Yes
		}
		return out
	}
	holders := []struct{ role, user, name string }{{"all", "", "everyone"}, {"a", "", "role:a"}, {"b", "", "role:b"}, {"", "ana", "person:ana"}}
	chain := []string{"space:s1", "category:k1", "channel:c1"}
	for range 2000 {
		base := some()
		now := spaces.PermissionSet{}
		for _, right := range base {
			now[right] = true
		}
		rules := []permit.Rule{{Layer: permit.Place, Place: chain[0], For: "everyone", Rules: answers(base, nil)}}
		for _, place := range chain[1:] {
			var overwrites []spaces.Overwrite
			for _, holder := range holders {
				allow, deny := some(), some()
				overwrites = append(overwrites, spaces.Overwrite{RoleID: holder.role, UserID: holder.user, Allow: allow, Deny: deny})
				rules = append(rules, permit.Rule{Layer: permit.Place, Place: place, For: holder.name, Rules: answers(allow, deny)})
			}
			now = spaces.ChannelPermissions(now, "all", []string{"a", "b"}, "ana", overwrites)
		}
		facts := &permit.Facts{Confirmed: true, Member: true, Roles: []string{"a", "b"}}
		for _, right := range rights {
			got := permit.Decide(permit.Permit{Person: "ana"}, facts, rules, permit.Call{Right: right, Chain: chain})
			if (got.Answer == permit.Yes) != now[right] {
				t.Fatalf("%s: got %+v, today %v\n%+v", right, got, now[right], rules)
			}
		}
	}
}
