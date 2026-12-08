package people

import (
	"context"
	"database/sql"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestABlockListsThePersonUntilUnblocked(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ben.Do(http.MethodPut, "/v1/blocks/"+ana.ID, nil).Want(http.StatusNoContent)
	ben.Do(http.MethodPut, "/v1/blocks/"+ana.ID, nil).Want(http.StatusNoContent)
	if blocked := blockedBy(ben); len(blocked) != 1 || blocked[0].UserID != ana.ID || blocked[0].Username != ana.Username {
		t.Fatalf("ben's block list = %+v, want ana", blocked)
	}
	if blocked := blockedBy(ana); len(blocked) != 0 {
		t.Fatalf("ana's block list = %+v, want nobody", blocked)
	}
	ben.Do(http.MethodDelete, "/v1/blocks/"+ana.ID, nil).Want(http.StatusNoContent)
	if blocked := blockedBy(ben); len(blocked) != 0 {
		t.Fatalf("ben's block list after unblocking = %+v", blocked)
	}
	s.Anonymous().Do(http.MethodGet, "/v1/blocks", nil).Want(http.StatusUnauthorized)
}

func TestABlockKeepsTheInvitationOutEitherWay(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ben.Do(http.MethodPut, "/v1/blocks/"+ana.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"username": ben.Username}).Want(http.StatusForbidden)
	ben.Do(http.MethodDelete, "/v1/blocks/"+ana.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodPut, "/v1/blocks/"+ben.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"username": ben.Username}).Want(http.StatusForbidden)
	ana.Do(http.MethodDelete, "/v1/blocks/"+ben.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"username": ben.Username}).Want(http.StatusCreated)
}

func TestNobodyCanBlockThemselvesOrSomeoneWhoDoesNotExist(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPut, "/v1/blocks/"+ana.ID, nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/blocks/00000000-0000-0000-0000-000000000000", nil).Want(http.StatusNotFound)
}

func TestSharedSpacesShowOnlyWhatBothHave(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Space("Private")
	ana.Invite(space, ben)
	var shared struct {
		Spaces []struct {
			ID string `json:"id"`
		} `json:"spaces"`
	}
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/shared-spaces", nil).Want(http.StatusOK).Decode(&shared)
	if len(shared.Spaces) != 1 || shared.Spaces[0].ID != space {
		t.Fatalf("shared spaces %+v", shared.Spaces)
	}
	ana.Do(http.MethodGet, "/v1/people/"+ana.ID+"/shared-spaces", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, "/v1/people/00000000-0000-0000-0000-000000000000/shared-spaces", nil).Want(http.StatusNotFound)
	s.Anonymous().Do(http.MethodGet, "/v1/people/"+ana.ID+"/shared-spaces", nil).Want(http.StatusUnauthorized)
}

func TestAStatusRoundTripsAndRejectsWhatItCannotHold(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	if got := ana.Do(http.MethodGet, "/v1/me/status", nil).Want(http.StatusOK).Map()["chosen"]; got != "online" {
		t.Fatalf("default status %v", got)
	}
	saved := ana.Do(http.MethodPut, "/v1/me/status", map[string]string{"chosen": "dnd", "custom_text": " Focusing ", "custom_emoji": "🎧"}).Want(http.StatusOK).Map()
	if saved["chosen"] != "dnd" || saved["custom_text"] != "Focusing" {
		t.Fatalf("saved status %v", saved)
	}
	partial := ana.Do(http.MethodPut, "/v1/me/status?fields=chosen", map[string]string{"chosen": "invisible", "custom_text": "ignored"}).Want(http.StatusOK).Map()
	if partial["chosen"] != "invisible" || partial["custom_text"] != "Focusing" {
		t.Fatalf("a partial update touched other fields: %v", partial)
	}
	read := ana.Do(http.MethodGet, "/v1/me/status", nil).Want(http.StatusOK).Map()
	if read["chosen"] != "invisible" || read["custom_emoji"] != "🎧" {
		t.Fatalf("status read back %v", read)
	}
	ana.Do(http.MethodPut, "/v1/me/status", map[string]string{"chosen": "away_forever"}).Want(http.StatusBadRequest)
	long := make([]byte, 200)
	for i := range long {
		long[i] = 'x'
	}
	ana.Do(http.MethodPut, "/v1/me/status", map[string]string{"chosen": "online", "custom_text": string(long)}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/status", "[]").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodGet, "/v1/me/status", nil).Want(http.StatusUnauthorized)
}

func TestStatusesAndNoticesBelongToTheSignedInPerson(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Invite(ana.Space("Harbor"), ben)
	var statuses struct {
		Statuses []map[string]any `json:"statuses"`
	}
	ana.Do(http.MethodGet, "/v1/statuses", nil).Want(http.StatusOK).Decode(&statuses)
	addNotice(t, s, ana.ID, "notice_ana_"+ana.ID)
	addNotice(t, s, ben.ID, "notice_ben_"+ben.ID)
	ana.Do(http.MethodPost, "/v1/me/notices/notice_ben_"+ben.ID+"/seen", nil).Want(http.StatusNoContent)
	if noticesOf(ben) != 1 {
		t.Fatal("ana marked ben's notice seen")
	}
	if noticesOf(ana) != 1 {
		t.Fatal("ana does not see her notice")
	}
	ana.Do(http.MethodPost, "/v1/me/notices/notice_ana_"+ana.ID+"/seen", nil).Want(http.StatusNoContent)
	if noticesOf(ana) != 0 {
		t.Fatal("a seen notice is still listed")
	}
	s.Anonymous().Do(http.MethodGet, "/v1/statuses", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodGet, "/v1/me/notices", nil).Want(http.StatusUnauthorized)
}

func addNotice(t *testing.T, s *apitest.Server, userID, id string) {
	t.Helper()
	err := s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO account_notices(id,user_id,kind) VALUES($1,$2,'space_removed')`, id, userID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func noticesOf(p *apitest.Person) int {
	var notices struct {
		Notices []map[string]any `json:"notices"`
	}
	p.Do(http.MethodGet, "/v1/me/notices", nil).Want(http.StatusOK).Decode(&notices)
	return len(notices.Notices)
}
