package spacechat

import (
	"context"
	"database/sql"
	"net/http"
	"testing"

	mailjet "github.com/misty-org/misty-server/internal/platform/email"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const operatorToken = "journey-operator-token-0123456789abcdef"

func TestTheOperatorSetsAMembersBoostsAndMembersSeeThem(t *testing.T) {
	t.Setenv("MISTY_OPERATOR_TOKEN", operatorToken)
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	operator := s.Anonymous()
	bearer := apitest.Header{"Authorization": "Bearer " + operatorToken}
	path := "/operator/v1/spaces/" + space + "/boosts/" + ben.ID
	operator.Do(http.MethodPut, path, map[string]int64{"boosts": 4}).Want(http.StatusUnauthorized)
	operator.Do(http.MethodPut, path, map[string]int64{"boosts": 4}, apitest.Header{"Authorization": "Bearer wrong"}).
		Want(http.StatusUnauthorized)
	got := operator.Do(http.MethodPut, path, map[string]int64{"boosts": 4}, bearer).Want(http.StatusOK).Map()
	if got["space"].(map[string]any)["id"] != space {
		t.Fatalf("operator view %v", got)
	}
	operator.Do(http.MethodGet, "/operator/v1/spaces/"+space, nil, bearer).Want(http.StatusOK)
	var state struct {
		Boosters []struct {
			UserID string `json:"user_id"`
			Boosts int64  `json:"boosts"`
		} `json:"boosters"`
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil).Want(http.StatusOK).Decode(&state)
	if len(state.Boosters) != 1 || state.Boosters[0].Boosts != 4 {
		t.Fatalf("boosts %+v", state)
	}
	operator.Do(http.MethodPut, path, map[string]any{}, bearer).Want(http.StatusBadRequest)
	operator.Do(http.MethodPut, path, map[string]int64{"boosts": 1001}, bearer).Want(http.StatusBadRequest)
	operator.Do(http.MethodPut, path, "{", bearer).Want(http.StatusBadRequest)
	operator.Do(http.MethodPut, "/operator/v1/spaces/space_missing/boosts/"+ben.ID, map[string]int64{"boosts": 1}, bearer).
		Want(http.StatusNotFound)
	operator.Do(http.MethodGet, "/operator/v1/spaces/space_missing", nil, bearer).Want(http.StatusNotFound)
	operator.Do(http.MethodPut, path, map[string]int64{"boosts": 0}, bearer).Want(http.StatusOK)
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil).Want(http.StatusOK).Decode(&state)
	if len(state.Boosters) != 0 {
		t.Fatalf("boosts after clearing %+v", state)
	}
}

func outboxState(t *testing.T, s *apitest.Server, inviteID string) (string, bool) {
	t.Helper()
	var state string
	var link sql.NullString
	err := s.Database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT state,link FROM email_outbox WHERE invitation_id=$1 ORDER BY created_at DESC LIMIT 1`, inviteID).
			Scan(&state, &link)
	})
	if err != nil {
		t.Fatal(err)
	}
	return state, link.Valid
}

func TestAnInvitationEmailIsQueuedAndCancelledWithTheInvitation(t *testing.T) {
	t.Setenv("MAILJET_API_KEY", "journey-key")
	t.Setenv("MAILJET_SECRET_KEY", "journey-secret")
	t.Setenv("MISTY_EMAIL", "on")
	t.Setenv("MISTY_EMAIL_FROM", "hello@journey.test")
	baseURL := mailjet.BaseURL
	mailjet.BaseURL = "http://127.0.0.1:9"
	t.Cleanup(func() { mailjet.BaseURL = baseURL })
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	var sent struct {
		ID      string `json:"id"`
		Emailed bool   `json:"emailed"`
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": ben.Email}).Want(http.StatusCreated).Decode(&sent)
	if !sent.Emailed {
		t.Fatal("the invitation was not queued for email")
	}
	if state, hasLink := outboxState(t, s, sent.ID); state != "pending" || !hasLink {
		t.Fatalf("outbox %q with link %v", state, hasLink)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations/"+sent.ID+"/resend", nil).Want(http.StatusOK).Decode(&sent)
	if !sent.Emailed {
		t.Fatal("resending did not queue an email")
	}
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/invitations/"+sent.ID, nil).Want(http.StatusNoContent)
	if state, hasLink := outboxState(t, s, sent.ID); state != "cancelled" || hasLink {
		t.Fatalf("after revoking, outbox %q with link %v", state, hasLink)
	}
}
