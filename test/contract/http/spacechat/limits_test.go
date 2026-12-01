package spacechat

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func limit(t *testing.T, s *apitest.Server, p *apitest.Person, limits db.AccountLimits) {
	t.Helper()
	if err := s.Database.SetAccountLimits(context.Background(), p.ID, limits); err != nil {
		t.Fatal(err)
	}
}

func count(n int64) *int64 { return &n }

func TestTheSpaceCountLimitStopsANewSpace(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Space("Harbor")
	limit(t, s, ana, db.AccountLimits{Spaces: count(1)})
	got := ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Second"}, apitest.Key()).Want(http.StatusConflict).Map()
	if got["code"] != "spaces_limit_reached" {
		t.Fatalf("limit gave %v", got)
	}
}

func TestThePeopleLimitStopsAnotherInvitation(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	limit(t, s, ana, db.AccountLimits{SpaceMembers: count(2)})
	invite(ana, space, ben.Email)
	got := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": cat.Email}).Want(http.StatusConflict).Map()
	if got["code"] != "space_people_limit_reached" {
		t.Fatalf("limit gave %v", got)
	}
}

func TestTheSharedSpacesLimitStopsSharingAnotherSpace(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	first := ana.Space("Harbor")
	second := ana.Space("Lighthouse")
	ana.Invite(first, ben)
	limit(t, s, ana, db.AccountLimits{SharedSpaces: count(1)})
	got := ana.Do(http.MethodPost, "/v1/spaces/"+second+"/invitations", map[string]string{"email": cat.Email}).Want(http.StatusConflict).Map()
	if got["code"] != "space_limit_reached" {
		t.Fatalf("limit gave %v", got)
	}
}

func TestTheIntegrationLimitStopsAnotherIntegration(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	limit(t, s, ana, db.AccountLimits{IntegrationsPerSpace: count(1)})
	newIntegration(ana, space, "First")
	got := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Second", "access": []string{"rooms.read"}}).
		Want(http.StatusConflict).Map()
	if got["code"] != "space_integration_limit_reached" {
		t.Fatalf("limit gave %v", got)
	}
}

func TestAChatHoldsAtMostFiftyPins(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		sent, _, err := s.Database.CreateSpaceMessageWithReferencesAndClientNonce(ctx, ana.ID, space,
			[]db.MessageSpan{{Type: "text", Text: "pin " + strconv.Itoa(i)}}, nil, nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Database.SetSpaceMessagePinned(ctx, ana.ID, space, "", sent.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	extra := postSpaceMessage(ana, space, "one too many")
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/messages/"+extra.ID+"/pin", nil).Want(http.StatusConflict)
}

func TestAnExpiredInvitationCannotBeUsed(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	sent := invite(ana, space, ben.Email)
	err := s.Database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE space_invitations SET expires_at=NOW()-interval '1 minute' WHERE id=$1`, sent.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ben.Do(http.MethodPost, "/v1/spaces/invitations/"+sent.ID+"/accept", nil).Want(http.StatusGone)
	ben.Do(http.MethodGet, "/v1/space-invitations/"+linkToken(t, sent.Link), nil).Want(http.StatusNotFound)
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
}
