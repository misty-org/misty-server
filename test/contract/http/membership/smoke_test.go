package membership

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAMemberReachesTheSpaceAndAStrangerDoesNot(t *testing.T) {
	s := apitest.Start(t)
	owner, member, stranger := s.Person("owner"), s.Person("member"), s.Person("stranger")
	space := owner.Space("Harbor")
	owner.Invite(space, member)
	member.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK)
	if code := stranger.Do(http.MethodGet, "/v1/spaces/"+space, nil).Code; code < 400 || code >= 500 {
		t.Fatalf("a stranger reached the Space: %d", code)
	}
}
