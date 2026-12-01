package realtimeauth

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const operatorSecret = "operator-secret-for-realtimeauth"

func operatorServer(t *testing.T) (*apitest.Server, *apitest.Person) {
	t.Helper()
	t.Setenv("MISTY_OPERATOR_TOKEN", operatorSecret)
	t.Setenv("MISTY_AUTH_SIGNING_KEY", "cmVhbHRpbWVhdXRoLXRlc3Qtc2lnbmluZy1rZXktMzItYnl0ZXMtbG9uZw==")
	s := apitest.Start(t)
	operator := s.Anonymous()
	operator.Bearer = operatorSecret
	return s, operator
}

func accountOf(r apitest.Response) map[string]any {
	account, _ := r.Map()["account"].(map[string]any)
	return account
}

func TestTheOperatorAPIOnlyAnswersTheOperatorToken(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	ana.Do(http.MethodGet, "/operator/v1/accounts", nil).Want(http.StatusUnauthorized)
	wrong := s.Anonymous()
	wrong.Bearer = "not-the-operator"
	got := wrong.Do(http.MethodGet, "/operator/v1/accounts/"+ana.ID, nil).Want(http.StatusUnauthorized)
	if got.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("no challenge")
	}
	wrong.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/suspend", nil).Want(http.StatusUnauthorized)
	operator.Do(http.MethodGet, "/operator/v1/accounts/"+ana.ID, nil).Want(http.StatusOK)
}

func TestWithoutAnOperatorTokenThereIsNoOperatorAPI(t *testing.T) {
	t.Setenv("MISTY_OPERATOR_TOKEN", "")
	s := apitest.Start(t)
	operator := s.Anonymous()
	operator.Bearer = "anything"
	operator.Do(http.MethodGet, "/operator/v1/accounts", nil).Want(http.StatusNotFound)
}

func TestTheOperatorFindsAndCreatesAccounts(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	var listed struct {
		Accounts []map[string]any `json:"accounts"`
	}
	operator.Do(http.MethodGet, "/operator/v1/accounts?email="+ana.Email+"&limit=5", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Accounts) != 1 || listed.Accounts[0]["id"] != ana.ID {
		t.Fatalf("listed %v", listed)
	}
	operator.Do(http.MethodGet, "/operator/v1/accounts?q="+ana.Username, nil).Want(http.StatusOK)
	operator.Do(http.MethodGet, "/operator/v1/accounts/00000000-0000-4000-8000-000000000000", nil).Want(http.StatusNotFound)

	email := "made_" + ana.Username + "@operator.test"
	created := operator.Do(http.MethodPost, "/operator/v1/accounts", map[string]any{"email": email, "limits": map[string]any{"spaces": 3}}).Want(http.StatusCreated)
	account := accountOf(created)
	key, _ := account["setup_key"].(string)
	if !strings.HasPrefix(key, "misty_setup_") || account["setup_link"] == "" {
		t.Fatalf("created %v", account)
	}
	again := accountOf(operator.Do(http.MethodPost, "/operator/v1/accounts", map[string]any{"email": email}).Want(http.StatusOK))
	if again["id"] != account["id"] || again["setup_key"] != nil {
		t.Fatalf("a repeated create issued another key: %v", again)
	}
	operator.Do(http.MethodPost, "/operator/v1/accounts", map[string]any{"email": "not an email"}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPost, "/operator/v1/accounts", map[string]any{"email": "x@operator.test", "limits": map[string]any{"wings": 1}}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPost, "/operator/v1/accounts", map[string]any{"email": "x@operator.test", "limits": map[string]any{"spaces": -1}}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPost, "/operator/v1/accounts", "{").Want(http.StatusBadRequest)

	redeemed := s.Anonymous().Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": strings.ToUpper(key)}).Want(http.StatusOK).Map()
	if redeemed["email"] != email || redeemed["password_reset_token"] == "" {
		t.Fatalf("redeemed %v", redeemed)
	}
	s.Anonymous().Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": key}).Want(http.StatusUnauthorized)

	fresh := accountOf(operator.Do(http.MethodPost, "/operator/v1/accounts/"+account["id"].(string)+"/setup-key", nil).Want(http.StatusOK))
	if fresh["setup_key"] == "" || fresh["setup_key"] == key {
		t.Fatalf("new setup key %v", fresh)
	}
	operator.Do(http.MethodPost, "/operator/v1/accounts/00000000-0000-4000-8000-000000000000/setup-key", nil).Want(http.StatusNotFound)
}

func TestTheOperatorSetsAndClearsLimits(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	path := "/operator/v1/accounts/" + ana.ID
	operator.Do(http.MethodPatch, path, map[string]any{"limits": map[string]any{"spaces": 2, "storage_bytes": 1000, "searches_per_month": 5}, "period_anchor": "2026-01-15T00:00:00Z"}).Want(http.StatusOK)
	operator.Do(http.MethodPatch, path, map[string]any{"limits": map[string]any{"storage_bytes": nil}, "period_anchor": nil}).Want(http.StatusOK)
	operator.Do(http.MethodPatch, path, map[string]any{"period_anchor": "next tuesday"}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPatch, path, map[string]any{"limits": map[string]any{"spaces": "two"}}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPatch, path, map[string]any{"limits": nil}).Want(http.StatusOK)
	operator.Do(http.MethodPatch, "/operator/v1/accounts/00000000-0000-4000-8000-000000000000", map[string]any{"limits": map[string]any{"spaces": 1}}).Want(http.StatusNotFound)

	operator.Do(http.MethodPatch, path, map[string]any{"limits": map[string]any{"spaces": 0}}).Want(http.StatusOK)
	got := ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Over"}, apitest.Key()).Want(http.StatusConflict)
	if got.Map()["code"] != "spaces_limit_reached" {
		t.Fatalf("got %s", got.Body.String())
	}
	operator.Do(http.MethodPatch, path, map[string]any{"limits": map[string]any{"spaces": nil}}).Want(http.StatusOK)
	ana.Space("Allowed")
}

func TestSuspendingAnAccountStopsItUntilResumed(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	path := "/operator/v1/accounts/" + ana.ID
	operator.Do(http.MethodPost, path+"/suspend", nil).Want(http.StatusOK)
	ana.Do(http.MethodGet, "/v1/me/settings", nil).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusForbidden)
	suspended := s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}).Want(http.StatusForbidden).Map()
	proof, _ := suspended["proof"].(string)
	if suspended["code"] != "account_suspended" || proof == "" {
		t.Fatalf("suspended sign-in %v", suspended)
	}
	found := accountOf(operator.Do(http.MethodPost, "/operator/v1/accounts/proof", map[string]string{"proof": proof}).Want(http.StatusOK))
	if found["id"] != ana.ID {
		t.Fatalf("proof named %v", found)
	}
	operator.Do(http.MethodPost, "/operator/v1/accounts/proof", map[string]string{"proof": "forged"}).Want(http.StatusBadRequest)

	operator.Do(http.MethodPost, path+"/resume", nil).Want(http.StatusOK)
	s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}).Want(http.StatusOK)
	operator.Do(http.MethodPost, "/operator/v1/accounts/00000000-0000-4000-8000-000000000000/suspend", nil).Want(http.StatusNotFound)
	operator.Do(http.MethodPost, "/operator/v1/accounts/00000000-0000-4000-8000-000000000000/resume", nil).Want(http.StatusNotFound)
}

func TestClosingAnAccountSchedulesItsDeletion(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	path := "/operator/v1/accounts/" + ana.ID + "/close"
	operator.Do(http.MethodPost, path, map[string]any{"delete_after_days": 0}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPost, path, map[string]any{"delete_after_days": 400}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPost, path, map[string]any{"keep_url": "http://insecure.example"}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPost, "/operator/v1/accounts/00000000-0000-4000-8000-000000000000/close", map[string]any{}).Want(http.StatusNotFound)
	operator.Do(http.MethodPost, path, map[string]any{"delete_after_days": 7, "keep_url": "https://keep.example/pro"}).Want(http.StatusOK)
	if me := ana.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map(); me["delete_at"] == nil {
		t.Fatalf("a closing account shows no deletion date: %v", me)
	}
	ana.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": "Late"}, apitest.Key()).Want(http.StatusForbidden)
	operator.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/resume", nil).Want(http.StatusOK)
}

func TestTheOperatorReadsASpaceAndSetsItsBoosts(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	space := ana.Space("Boosted")
	operator.Do(http.MethodGet, "/operator/v1/spaces/"+space, nil).Want(http.StatusOK)
	operator.Do(http.MethodGet, "/operator/v1/spaces/00000000-0000-4000-8000-000000000000", nil).Want(http.StatusNotFound)
	boosts := "/operator/v1/spaces/" + space + "/boosts/" + ana.ID
	operator.Do(http.MethodPut, boosts, map[string]any{"boosts": 2}).Want(http.StatusOK)
	operator.Do(http.MethodPut, boosts, map[string]any{}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPut, boosts, map[string]any{"boosts": 5000}).Want(http.StatusBadRequest)
	operator.Do(http.MethodPut, "/operator/v1/spaces/00000000-0000-4000-8000-000000000000/boosts/"+ana.ID, map[string]any{"boosts": 1}).Want(http.StatusNotFound)
}

func TestTheOperatorExportNeedsTheToken(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/export", nil).Want(http.StatusUnauthorized)
	if got := operator.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/export", nil); got.Code >= 500 || got.Code == http.StatusUnauthorized {
		t.Fatalf("export %d %s", got.Code, got.Body.String())
	}
}

func TestAnAccountProofLetsTheOperatorFindOnlyThatAccount(t *testing.T) {
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	s.Anonymous().Do(http.MethodPost, "/v1/me/account-proof", nil).Want(http.StatusUnauthorized)
	proof, _ := ana.Do(http.MethodPost, "/v1/me/account-proof", nil).Want(http.StatusOK).Map()["proof"].(string)
	if found := accountOf(operator.Do(http.MethodPost, "/operator/v1/accounts/proof", map[string]string{"proof": proof}).Want(http.StatusOK)); found["id"] != ana.ID {
		t.Fatalf("proof found %v", found)
	}
	payload, signature, _ := strings.Cut(proof, ".")
	for _, forged := range []string{"!!.!!", payload + ".!!", payload + "." + strings.Repeat("A", len(signature)), "e30." + signature} {
		operator.Do(http.MethodPost, "/operator/v1/accounts/proof", map[string]string{"proof": forged}).Want(http.StatusBadRequest)
	}
}

func TestASpacesBoostsAreReadOnlyByItsMembers(t *testing.T) {
	s, operator := operatorServer(t)
	ana, cy := s.Person("ana"), s.Person("cy")
	space := ana.Space("Boosted")
	operator.Do(http.MethodPut, "/operator/v1/spaces/"+space+"/boosts/"+ana.ID, map[string]any{"boosts": 3}).Want(http.StatusOK)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil).Want(http.StatusOK)
	if got := cy.Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil); got.Code != http.StatusForbidden && got.Code != http.StatusNotFound {
		t.Fatalf("a stranger read the boosts: %d", got.Code)
	}
	s.Anonymous().Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil).Want(http.StatusUnauthorized)
}
