package spacechat

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/spaces"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type integration struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Access    []string `json:"access"`
	KeyPrefix string   `json:"key_prefix"`
	Token     string   `json:"token"`
}

func newIntegration(p *apitest.Person, space, name string) integration {
	var out integration
	p.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": name, "access": []string{"rooms.read"}}).
		Want(http.StatusCreated).Decode(&out)
	return out
}

func storedTokenHash(t *testing.T, s *apitest.Server, id string) string {
	t.Helper()
	var hash string
	err := s.Database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT token_hash FROM space_integrations WHERE id=$1`, id).Scan(&hash)
	})
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestAnIntegrationTokenIsShownOnceAndOnlyItsHashIsKept(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	response := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Deploy bot", "access": []string{"rooms.write", "rooms.read"}}).
		Want(http.StatusCreated)
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the token response may be cached: %q", response.Header().Get("Cache-Control"))
	}
	var created integration
	response.Decode(&created)
	if !strings.HasPrefix(created.Token, "misty_int_") || !strings.HasPrefix(created.ID, "int_") {
		t.Fatalf("created %+v", created)
	}
	hash := storedTokenHash(t, s, created.ID)
	if hash == created.Token || hash != spaces.HashIntegrationToken(created.Token) {
		t.Fatalf("the server keeps %q for token %q", hash, created.Token)
	}
	listed := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/integrations", nil).Want(http.StatusOK)
	if strings.Contains(listed.Body.String(), created.Token) || strings.Contains(listed.Body.String(), hash) {
		t.Fatal("listing integrations shows the token or its hash")
	}
	members := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/members", nil).Want(http.StatusOK)
	if strings.Contains(members.Body.String(), created.Token) || !strings.Contains(members.Body.String(), created.ID) {
		t.Fatalf("the member list shows %s", members.Body.String())
	}
	var replaced map[string]string
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations/"+created.ID+"/token", nil).Want(http.StatusOK).Decode(&replaced)
	if replaced["token"] == created.Token || storedTokenHash(t, s, created.ID) != spaces.HashIntegrationToken(replaced["token"]) {
		t.Fatal("replacing the token did not replace its hash")
	}
}

func TestAnIntegrationIsRenamedAndRemoved(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	created := newIntegration(ana, space, "Deploy bot")
	var renamed integration
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/integrations/"+created.ID,
		map[string]any{"name": "Release bot", "access": []string{"rooms.write"}, "key_prefix": "releases/"}).
		Want(http.StatusOK).Decode(&renamed)
	if renamed.Name != "Release bot" || len(renamed.Access) != 1 || renamed.Access[0] != "rooms.write" || renamed.KeyPrefix != "releases/" {
		t.Fatalf("update gave %+v", renamed)
	}
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/integrations/"+created.ID, map[string]any{"key_prefix": nil}).Want(http.StatusOK)
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/integrations/"+created.ID, map[string]any{"access": "rooms.read"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/integrations/"+created.ID, map[string]any{"key_prefix": 7}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/integrations/"+created.ID, map[string]any{"name": ""}).Want(http.StatusBadRequest)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/integrations/"+created.ID, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/integrations/"+created.ID, nil).Want(http.StatusNotFound)
	var list struct {
		Integrations []integration `json:"integrations"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/integrations", nil).Want(http.StatusOK).Decode(&list)
	if len(list.Integrations) != 0 {
		t.Fatalf("a removed integration is listed: %+v", list)
	}
}

func TestAnIntegrationNeedsANameAndKnownAccess(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "", "access": []string{"rooms.read"}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Bot", "access": []string{}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Bot", "access": []string{"rooms.delete"}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": strings.Repeat("b", 65), "access": []string{"rooms.read"}}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Bot", "access": []string{"rooms.read"}, "key_prefix": strings.Repeat("p", 257)}).
		Want(http.StatusBadRequest)
	var prefixed integration
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Bot", "access": []string{"rooms.read"}, "key_prefix": "bots/"}).
		Want(http.StatusCreated).Decode(&prefixed)
	if prefixed.KeyPrefix != "bots/" {
		t.Fatalf("key prefix %q", prefixed.KeyPrefix)
	}
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/integrations/not-an-id", map[string]any{"name": "Bot"}).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations/not-an-id/token", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/integrations/not-an-id", nil).Want(http.StatusNotFound)
}

func TestIntegrationsStayInTheirSpaceAndWithTheirManagers(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	harbor := ana.Space("Harbor")
	ana.Invite(harbor, ben)
	other := ana.Space("Other")
	created := newIntegration(ana, harbor, "Deploy bot")
	for _, p := range []*apitest.Person{ben, eve} {
		refused(t, p.Do(http.MethodGet, "/v1/spaces/"+harbor+"/integrations", nil))
		refused(t, p.Do(http.MethodPost, "/v1/spaces/"+harbor+"/integrations", map[string]any{"name": "Mine", "access": []string{"rooms.read"}}))
		refused(t, p.Do(http.MethodPatch, "/v1/spaces/"+harbor+"/integrations/"+created.ID, map[string]any{"name": "Mine"}))
		refused(t, p.Do(http.MethodPost, "/v1/spaces/"+harbor+"/integrations/"+created.ID+"/token", nil))
		refused(t, p.Do(http.MethodDelete, "/v1/spaces/"+harbor+"/integrations/"+created.ID, nil))
	}
	refused(t, ana.Do(http.MethodPatch, "/v1/spaces/"+other+"/integrations/"+created.ID, map[string]any{"name": "Moved"}))
	refused(t, ana.Do(http.MethodDelete, "/v1/spaces/"+other+"/integrations/"+created.ID, nil))
	refused(t, ana.Do(http.MethodPost, "/v1/spaces/"+other+"/integrations/"+created.ID+"/token", nil))
	managers := role(ana, harbor, "Integrators", "integrations.manage")
	grant(ana, harbor, ben, managers)
	ben.Do(http.MethodGet, "/v1/spaces/"+harbor+"/integrations", nil).Want(http.StatusOK)
	s.Anonymous().Do(http.MethodPost, "/v1/spaces/"+harbor+"/integrations", map[string]any{"name": "Bot", "access": []string{"rooms.read"}}).
		Want(http.StatusUnauthorized)
}
