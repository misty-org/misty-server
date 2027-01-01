package testkit

import "github.com/misty-org/misty-server/internal/permit"

// GivenIn is what a run is started with that is kept to some Spaces and nothing else. Nil is every Space.
func GivenIn(spaceIDs []string) permit.Given {
	given := permit.Open()
	if spaceIDs != nil {
		given.Reach[permit.Space] = permit.Only{These: spaceIDs}
	}
	return given
}
