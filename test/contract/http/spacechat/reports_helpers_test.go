package spacechat

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const reportsOperatorToken = "operator-secret-for-reports"

type person struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

type report struct {
	Seq            int64  `json:"seq"`
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	Message        *struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
	Reported        person  `json:"reported"`
	Reason          string  `json:"reason"`
	Note            string  `json:"note"`
	Status          string  `json:"status"`
	SettledBy       string  `json:"settled_by"`
	SettledByUserID string  `json:"settled_by_user_id"`
	SpaceName       string  `json:"space_name"`
	Private         bool    `json:"private"`
	Reporter        *person `json:"reporter"`
}

type filed struct {
	Created bool `json:"created"`
	Report  struct {
		ID             string `json:"id"`
		ReportedUserID string `json:"reported_user_id"`
		Reason         string `json:"reason"`
		Note           string `json:"note"`
		SeenBy         string `json:"seen_by"`
	} `json:"report"`
}

func file(p *apitest.Person, space string, body map[string]any) apitest.Response {
	return p.Do(http.MethodPost, "/v1/spaces/"+space+"/reports", body)
}

func fileReport(p *apitest.Person, space string, body map[string]any) filed {
	var out filed
	file(p, space, body).Want(http.StatusCreated).Decode(&out)
	return out
}

func reportsAt(p *apitest.Person, path string) []report {
	var out struct {
		Reports []report `json:"reports"`
	}
	p.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&out)
	return out.Reports
}

func spaceReports(p *apitest.Person, space string) []report {
	return reportsAt(p, "/v1/spaces/"+space+"/reports")
}

func theReport(t *testing.T, list []report, id string) report {
	t.Helper()
	for _, item := range list {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("report %s is not listed in %+v", id, list)
	return report{}
}

func startWithOperator(t *testing.T) (*apitest.Server, *apitest.Person) {
	t.Helper()
	t.Setenv("MISTY_OPERATOR_TOKEN", reportsOperatorToken)
	s := apitest.Start(t)
	operator := s.Anonymous()
	operator.Bearer = reportsOperatorToken
	return s, operator
}

func removeMember(owner *apitest.Person, space string, member *apitest.Person) {
	owner.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+member.ID, nil).Want(http.StatusNoContent)
}
