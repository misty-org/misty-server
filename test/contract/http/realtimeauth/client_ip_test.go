package realtimeauth

import (
	"net/http"
	"testing"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const badSetupKey = "misty_setup_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func proxyServer(t *testing.T, trust string) *apitest.Server {
	t.Helper()
	t.Setenv("TRUST_PROXY_HEADERS", trust)
	t.Setenv("TRUSTED_PROXY_CIDRS", "198.51.100.0/24, 192.0.2.77")
	api.ResetTrustedProxyCacheForTest()
	t.Cleanup(api.ResetTrustedProxyCacheForTest)
	return apitest.Start(t)
}

func redeemFrom(s *apitest.Server, address string, headers apitest.Header) apitest.Response {
	client := s.Anonymous()
	client.Address = address
	return client.Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": badSetupKey}, headers)
}

func TestBehindATrustedProxyTheForwardedClientIsTheOneLockedOut(t *testing.T) {
	s := proxyServer(t, "true")
	for i := 0; i < 10; i++ {
		redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "203.0.113.7"}).Want(http.StatusUnauthorized)
	}
	redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "203.0.113.7"}).Want(http.StatusTooManyRequests)
	redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "203.0.113.7, 10.0.0.9"}).Want(http.StatusTooManyRequests)
	redeemFrom(s, "[::1]:443", apitest.Header{"X-Forwarded-For": "198.51.100.200, 203.0.113.7:5555"}).Want(http.StatusTooManyRequests)
	redeemFrom(s, "198.51.100.4:443", apitest.Header{"CF-Connecting-IP": "203.0.113.7"}).Want(http.StatusTooManyRequests)
	redeemFrom(s, "192.0.2.77:443", apitest.Header{"X-Real-IP": "203.0.113.7"}).Want(http.StatusTooManyRequests)

	redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "203.0.113.8"}).Want(http.StatusUnauthorized)
	redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "[2001:db8::7]:443"}).Want(http.StatusUnauthorized)
	redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "not-an-address, 203.0.113.7"}).Want(http.StatusTooManyRequests)
	redeemFrom(s, "10.0.0.7:443", apitest.Header{"X-Forwarded-For": "203.0.113.7, not-an-address"}).Want(http.StatusUnauthorized)
	redeemFrom(s, "192.0.2.50:443", apitest.Header{"X-Forwarded-For": "203.0.113.7"}).Want(http.StatusUnauthorized)
	redeemFrom(s, "192.0.2.50:443", apitest.Header{"CF-Connecting-IP": "203.0.113.7", "X-Real-IP": "203.0.113.7"}).Want(http.StatusUnauthorized)
}

func TestWithoutProxyTrustForwardedHeadersAreIgnored(t *testing.T) {
	s := proxyServer(t, "")
	for i := 0; i < 10; i++ {
		redeemFrom(s, "10.0.0.20:443", apitest.Header{"X-Forwarded-For": "203.0.113.30"}).Want(http.StatusUnauthorized)
	}
	redeemFrom(s, "10.0.0.20:443", apitest.Header{"X-Forwarded-For": "203.0.113.31", "CF-Connecting-IP": "203.0.113.32"}).Want(http.StatusTooManyRequests)
	redeemFrom(s, "10.0.0.21:443", apitest.Header{"X-Forwarded-For": "203.0.113.30"}).Want(http.StatusUnauthorized)
}

func TestSetupKeysRefuseMalformedAndSuspendedRedemptions(t *testing.T) {
	s, operator := operatorServer(t)
	guest := s.Anonymous()
	guest.Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": "misty_setup_short"}).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": "misty_setup_" + "11111111111111111111111111111111"}).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/setup-keys/redeem", "{").Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": badSetupKey}, apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)

	ana := s.Person("ana")
	fresh := accountOf(operator.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/setup-key", nil).Want(http.StatusOK))
	key, _ := fresh["setup_key"].(string)
	operator.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/suspend", nil).Want(http.StatusOK)
	got := s.Anonymous().Do(http.MethodPost, "/v1/setup-keys/redeem", map[string]string{"setup_key": key}).Want(http.StatusForbidden)
	if got.Map()["code"] != "account_suspended" {
		t.Fatalf("got %s", got.Body.String())
	}
}

func TestServerAlertsAreForTheServerOwnerOnly(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	email := "owner_" + ana.Username + "@journey.test"
	t.Setenv("MISTY_OWNER_EMAIL", email)
	owner, err := s.Database.GoogleUser(email, "subject-"+email)
	if err != nil {
		t.Fatal(err)
	}
	signedIn := s.Anonymous()
	signedIn.Bearer = bearerFor(t, s, owner.ID)

	s.Anonymous().Do(http.MethodGet, "/v1/server/alerts", nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodGet, "/v1/server/alerts", nil).Want(http.StatusForbidden)
	if got := signedIn.Do(http.MethodGet, "/v1/server/alerts", nil).Want(http.StatusOK).Map(); got["alerts"] == nil {
		t.Fatalf("alerts %v", got)
	}
	if me := signedIn.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map(); me["server_owner"] != true {
		t.Fatalf("me %v", me)
	}
}
