package spacechat

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func linkNode(t *testing.T, s *apitest.Server, space, uploader, id, target, visibility string) {
	t.Helper()
	cipher, nonce, err := s.Spaces.EncryptTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO space_nodes
			(id,space_id,kind,display_name,uploader_user_id,target_ciphertext,target_nonce,target_key_version,visibility)
			VALUES($1,$2,'link','Plans',$3,$4,$5,1,$6)`, id, space, uploader, cipher, nonce, visibility)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func nodeIDs(p *apitest.Person, space string) []string {
	var out struct {
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	}
	p.Do(http.MethodGet, "/v1/spaces/"+space+"/nodes", nil).Want(http.StatusOK).Decode(&out)
	ids := []string{}
	for _, node := range out.Nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

func TestALinkNodeResolvesOnceThroughAShortLivedTicket(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	linkNode(t, s, space, ana.ID, "node_plans", "https://docs.google.com/document/d/plans#heading", "public")
	if ids := nodeIDs(ben, space); len(ids) != 1 || ids[0] != "node_plans" {
		t.Fatalf("nodes %v", ids)
	}
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/nodes", nil))
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/node_plans/resolve", map[string]string{}))
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/node_plans/resolve", map[string]string{"disposition": "print"}).Want(http.StatusBadRequest)
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/node_missing/resolve", map[string]string{}))
	var ticket struct {
		Ticket    string `json:"ticket"`
		URL       string `json:"url"`
		ExpiresIn int    `json:"expires_in"`
	}
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/node_plans/resolve", map[string]string{}).Want(http.StatusCreated).Decode(&ticket)
	if ticket.Ticket == "" || ticket.ExpiresIn != 60 || !strings.HasSuffix(ticket.URL, ticket.Ticket) {
		t.Fatalf("ticket %+v", ticket)
	}
	redirect := s.Anonymous().Do(http.MethodGet, "/v1/spaces/resolve/"+ticket.Ticket, nil).Want(http.StatusFound)
	if location := redirect.Header().Get("Location"); location != "https://docs.google.com/document/d/plans" {
		t.Fatalf("redirected to %q", location)
	}
	s.Anonymous().Do(http.MethodGet, "/v1/spaces/resolve/"+ticket.Ticket, nil).Want(http.StatusForbidden)
	s.Anonymous().Do(http.MethodGet, "/v1/spaces/resolve/made-up", nil).Want(http.StatusForbidden)
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/node_plans/resolve", map[string]string{}).Want(http.StatusCreated).Decode(&ticket)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/nodes/node_plans", nil).Want(http.StatusNoContent)
	refused(t, s.Anonymous().Do(http.MethodGet, "/v1/spaces/resolve/"+ticket.Ticket, nil))
}

func TestALinkOutsideGoogleDriveIsNeverFollowed(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	linkNode(t, s, space, ana.ID, "node_evil", "https://evil.example/steal", "public")
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/node_evil/resolve", map[string]string{"disposition": "download"}).
		Want(http.StatusCreated).Decode(&ticket)
	ana.Do(http.MethodGet, "/v1/spaces/resolve/"+ticket.Ticket, nil).Want(http.StatusBadRequest)
}

func TestAPrivateNodeIsHiddenAndDeletedOnlyByItsUploader(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	linkNode(t, s, space, ben.ID, "node_mine", "https://drive.google.com/file/d/mine", "private")
	if ids := nodeIDs(ana, space); len(ids) != 0 {
		t.Fatalf("another member sees a private node: %v", ids)
	}
	refused(t, ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/nodes/node_mine", nil))
	ben.Do(http.MethodPut, "/v1/spaces/"+space+"/items/node/node_mine/visibility", map[string]string{"visibility": "public"}).Want(http.StatusOK)
	if ids := nodeIDs(ana, space); len(ids) != 1 {
		t.Fatalf("a public node is hidden: %v", ids)
	}
	ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/nodes/node_mine", nil).Want(http.StatusNoContent)
	if ids := nodeIDs(ben, space); len(ids) != 0 {
		t.Fatalf("a deleted node is listed: %v", ids)
	}
}

func TestItemVisibilityNeedsAKnownKindAndValue(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	created := newNote(ana, space, map[string]any{"title": "Log"})
	path := "/v1/spaces/" + space + "/items/note/" + created.ID + "/visibility"
	ana.Do(http.MethodPut, path, map[string]string{"visibility": "secret"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/items/spaceship/"+created.ID+"/visibility", map[string]string{"visibility": "public"}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path, "{").Want(http.StatusBadRequest)
	refused(t, eve.Do(http.MethodPut, path, map[string]string{"visibility": "public"}))
	got := ana.Do(http.MethodPut, path, map[string]string{"visibility": "private"}).Want(http.StatusOK).Map()
	if got["visibility"] != "private" || got["kind"] != "note" || got["id"] != created.ID {
		t.Fatalf("visibility gave %v", got)
	}
}

func TestPersonalItemStateIsKeptPerPerson(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	path := "/v1/spaces/" + space + "/item-state"
	favorite := true
	got := ana.Do(http.MethodPatch, path, map[string]any{"item_key": "note:abc", "favorite": favorite}).Want(http.StatusOK).Map()
	if got["item_key"] != "note:abc" || got["favorite"] != true {
		t.Fatalf("item state %v", got)
	}
	ana.Do(http.MethodPatch, path, map[string]any{"item_key": "chat:general", "opened": true}).Want(http.StatusOK)
	var mine, theirs struct {
		Items []map[string]any `json:"items"`
	}
	ana.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&mine)
	ben.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&theirs)
	if len(mine.Items) != 2 || len(theirs.Items) != 0 {
		t.Fatalf("ana has %v, ben has %v", mine.Items, theirs.Items)
	}
	ana.Do(http.MethodPatch, path, map[string]any{"item_key": "spaceship:1", "favorite": true}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, path, map[string]any{"item_key": "note:abc"}).Want(http.StatusBadRequest)
	refused(t, eve.Do(http.MethodGet, path, nil))
	refused(t, eve.Do(http.MethodPatch, path, map[string]any{"item_key": "note:abc", "opened": true}))
}

func TestSearchAcrossSpacesFindsOnlyWhatThePersonCanSee(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	postSpaceMessage(ana, space, "the lantern is lit")
	newNote(ana, space, map[string]any{"title": "Lantern care", "markdown": "Trim the lantern wick."})
	var found struct {
		Results []struct {
			Kind    string `json:"kind"`
			SpaceID string `json:"space_id"`
		} `json:"results"`
	}
	ana.Do(http.MethodGet, "/v1/search?q=lantern", nil).Want(http.StatusOK).Decode(&found)
	kinds := map[string]bool{}
	for _, hit := range found.Results {
		kinds[hit.Kind] = true
	}
	if !kinds["note"] || !kinds["message"] {
		t.Fatalf("search found %+v", found)
	}
	ana.Do(http.MethodGet, "/v1/search?q=lantern&kinds=notes&space_id="+space+"&limit=5", nil).Want(http.StatusOK).Decode(&found)
	for _, hit := range found.Results {
		if hit.Kind != "note" {
			t.Fatalf("a notes-only search returned %q", hit.Kind)
		}
	}
	ana.Do(http.MethodGet, "/v1/search?q=lantern&kinds=messages", nil).Want(http.StatusOK)
	ana.Do(http.MethodGet, "/v1/search?q=lantern&kinds=spaceships", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/search?q=", nil).Want(http.StatusBadRequest)
	eve.Do(http.MethodGet, "/v1/search?q=lantern", nil).Want(http.StatusOK).Decode(&found)
	if len(found.Results) != 0 {
		t.Fatalf("a stranger found %+v", found)
	}
	refused(t, eve.Do(http.MethodGet, "/v1/search?q=lantern&space_id="+space, nil))
	s.Anonymous().Do(http.MethodGet, "/v1/search?q=lantern", nil).Want(http.StatusUnauthorized)
}

func TestSpacePeopleListsWhoSharesASpace(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	var people struct {
		People []struct {
			ID string `json:"user_id"`
		} `json:"people"`
	}
	ana.Do(http.MethodGet, "/v1/me/space-people", nil).Want(http.StatusOK).Decode(&people)
	if len(people.People) != 1 || people.People[0].ID != ben.ID {
		t.Fatalf("ana's people %+v", people)
	}
	eve.Do(http.MethodGet, "/v1/me/space-people", nil).Want(http.StatusOK).Decode(&people)
	if len(people.People) != 0 {
		t.Fatalf("a stranger's people %+v", people)
	}
	s.Anonymous().Do(http.MethodGet, "/v1/me/space-people", nil).Want(http.StatusUnauthorized)
}

func TestALinkThatIsNotHTTPSOrCannotBeDecryptedIsNeverFollowed(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	linkNode(t, s, space, ana.ID, "node_plain", "http://drive.google.com/file/d/plain", "public")
	err := s.Database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO space_nodes
			(id,space_id,kind,display_name,uploader_user_id,target_ciphertext,target_nonce,target_key_version,visibility)
			VALUES('node_broken',$1,'link','Broken',$2,'\x00','\x000000000000000000000000','1','public')`, space, ana.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"node_plain", "node_broken"} {
		var ticket struct {
			Ticket string `json:"ticket"`
		}
		ana.Do(http.MethodPost, "/v1/spaces/"+space+"/nodes/"+node+"/resolve", map[string]string{}).Want(http.StatusCreated).Decode(&ticket)
		response := ana.Do(http.MethodGet, "/v1/spaces/resolve/"+ticket.Ticket, nil)
		if response.Code < 400 || response.Header().Get("Location") != "" {
			t.Fatalf("%s was followed: %d %q", node, response.Code, response.Header().Get("Location"))
		}
	}
}
