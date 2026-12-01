package realtimeauth

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAnIntegrationTokenExchangesUntilTheIntegrationIsRemoved(t *testing.T) {
	s := apitest.Start(t)
	ana, bo := s.Person("ana"), s.Person("bo")
	space := ana.Space("Bots")
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Deploy bot", "access": []string{"rooms.write"}}, apitest.Key()).
		Want(http.StatusCreated).Decode(&created)
	if created.Token == "" {
		t.Fatal("no integration token")
	}
	bo.Do(http.MethodPost, "/v1/spaces/"+space+"/integrations", map[string]any{"name": "Intruder", "access": []string{"rooms.write"}}, apitest.Key()).Want(http.StatusForbidden)

	guest := s.Anonymous()
	exchanged := guest.Do(http.MethodPost, "/v1/auth/integration", map[string]string{"token": "  " + created.Token + " "}).Want(http.StatusOK).Map()
	integration, _ := exchanged["integration"].(map[string]any)
	if exchanged["access_token"] == "" || integration["id"] != created.ID || integration["space_id"] != space {
		t.Fatalf("exchange %v", exchanged)
	}
	bot := s.Anonymous()
	bot.Bearer, _ = exchanged["access_token"].(string)
	bot.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)

	guest.Do(http.MethodPost, "/v1/auth/integration", map[string]string{"token": "not-a-token"}).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/auth/integration", map[string]string{"token": "misty_int_" + strings.Repeat("0", 43)}).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/auth/integration", "{").Want(http.StatusBadRequest)

	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/integrations/"+created.ID, nil, apitest.Key()).Want(http.StatusNoContent)
	guest.Do(http.MethodPost, "/v1/auth/integration", map[string]string{"token": created.Token}).Want(http.StatusUnauthorized)
}
