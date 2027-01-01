package app

import (
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	. "github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

// refusedToRuns are the routes a run's pass doesn't open. A pass that names an open route nobody serves is a mistake.
func refusedToRuns(t *testing.T, server *Server) []string {
	t.Helper()
	unserved, refused := api.RunPassRoutes(), []string{}
	if err := chi.Walk(server.Router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		pattern := method + " " + strings.TrimPrefix(path, "/v1")
		at := slices.Index(unserved, pattern)
		if at < 0 || !strings.HasPrefix(path, "/v1/") {
			refused = append(refused, method+" "+path)
			return nil
		}
		unserved = slices.Delete(unserved, at, at+1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(unserved) > 0 {
		t.Errorf("passes open routes that don't exist: %v", unserved)
	}
	slices.Sort(refused)
	return refused
}

// TestEveryRouteIsOpenedOrRefusedToRuns makes whoever adds a route decide whether agents may use it: put it in
// runRoutes, or in this list.
func TestEveryRouteIsOpenedOrRefusedToRuns(t *testing.T) {
	t.Setenv("MISTY_ENVIRONMENT", "")
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	refused := refusedToRuns(t, server)
	const listPath = "run_pass_refused.golden"
	if config.Getenv("UPDATE_ROUTE_GOLDEN") == "1" {
		if err := os.WriteFile(listPath, []byte(strings.Join(refused, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(listPath)
	if err != nil {
		t.Fatal(err)
	}
	listed := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for _, route := range refused {
		if !slices.Contains(listed, route) {
			t.Errorf("%s: may an agent use it? Add it to runRoutes, or to %s", route, listPath)
		}
	}
	for _, route := range listed {
		if !slices.Contains(refused, route) {
			t.Errorf("%s is in %s, but it is gone or open to agents now", route, listPath)
		}
	}
}

var routeParam = regexp.MustCompile(`\{[^}]*\}|\*`)

func TestARunsPassOpensNothingElse(t *testing.T) {
	server := attackServer(t)
	user, err := server.Database.CreateUserWithUsername("walker_"+attackRun, attackEmail("walker"), "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	seedConfirmedDevice(t, server, user.ID, provingMacID)
	started, err := server.Database.StartRun(t.Context(), user.ID, db.StartRunInput{ID: "run_walk_" + attackRun, Kind: "agent", SessionID: "chat_1", DeviceID: provingMacID, Given: permit.Open()})
	if err != nil {
		t.Fatal(err)
	}
	client := &attackClient{t: t, server: server, address: "198.51.100.70:4000"}
	pass := map[string]string{"Authorization": "Bearer " + started.Pass.Token}
	for _, route := range refusedToRuns(t, server) {
		method, path, _ := strings.Cut(route, " ")
		answer := client.do(method, routeParam.ReplaceAllString(path, "x"), nil, pass)
		if answer.Code != http.StatusForbidden || !strings.Contains(answer.Body.String(), "run_pass_forbidden") {
			t.Errorf("%s with a run's pass = %d %s", route, answer.Code, answer.Body.String())
		}
	}
	if answer := client.do(http.MethodGet, "/v1/me/runs/document?page=calendar", nil, map[string]string{"Authorization": "Bearer " + db.RunPassTokenPrefix + strings.Repeat("x", 43)}); answer.Code != http.StatusUnauthorized {
		t.Fatalf("a pass nobody gave out = %d %s", answer.Code, answer.Body.String())
	}
}
