package api

import (
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// This interactive fixture is opt-in. It listens on loopback and uses only the
// ephemeral database and signed-in scripted provider from test-background-host.
func TestSimulatorHostContract(t *testing.T) {
	binary := os.Getenv("MISTY_TEST_HOST_BIN")
	if binary == "" || os.Getenv("MISTY_QA_SIMULATOR") != "1" {
		t.Skip("run scripts/test-background-host.sh with MISTY_QA_SIMULATOR=1")
	}
	runClientHostContract(t, binary, false)
}

func runClientHostContract(t *testing.T, binary string, web bool) {
	f := backgroundFixture{spaceRouteFixture: newSpaceRouteFixture(t)}
	ctx := t.Context()
	user, space := f.owner, f.space.ID
	channels, err := f.database.SpaceConversations(ctx, user, space)
	if err != nil || len(channels) == 0 {
		t.Fatalf("main channel: %v", err)
	}
	channel := channels[0].ID
	threads, err := f.database.AgentThreads(ctx, user, space, channel)
	if err != nil || len(threads) == 0 {
		t.Fatalf("main thread: %v", err)
	}
	thread := threads[0].ID
	rt := NewRealtimeService(f.database, f.database.DSN)
	if err = rt.Start(); err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	t.Setenv("MISTY_AGENT_MENTIONS", "1")
	store := NewMemoryLibraryObjectStore()
	service := NewAgentThreadService(f.database, rt, store)
	spaces := &SpacesService{database: f.database}
	f.mountBackgroundRoutes(service, spaces)
	pattern := "/spaces/{spaceID}/conversations/{conversationID}/agent-threads/{threadID}"
	f.router.Post("/login", Login(f.database))
	f.router.Get("/me", GetMe(f.database))
	f.router.Get("/me/settings", GetSettings(f.database))
	f.router.Get("/me/events", spaces.AccountEvents())
	f.router.Get("/me/devices", ListDevices(f.database, rt))
	f.router.Get("/spaces", spaces.Spaces())
	f.router.Get("/spaces/{spaceID}", spaces.Space())
	f.router.Get("/spaces/{spaceID}/roles", spaces.Roles())
	f.router.Get("/spaces/{spaceID}/members", spaces.Members())
	f.router.Get("/spaces/{spaceID}/conversations/{conversationID}/devices", spaces.ChannelDevices())
	f.router.Get("/spaces/{spaceID}/conversations/{conversationID}/agent-threads", service.Threads())
	f.router.Get("/spaces/{spaceID}/agent-threads", service.SpaceThreads())
	f.router.Get("/personal/agents", service.PersonalAgents())
	f.router.Get("/activity", service.Activity())
	f.router.Get(pattern+"/queue", service.Queue())
	f.router.Post(pattern+"/read", service.Read())
	f.router.Put("/me/sessions/current/push", SetPushTarget(f.database))
	f.router.Put("/me/sessions/current/push/filter", SetPushFilter(f.database))
	f.router.Put("/me/sessions/current/push/activities/{threadID}", SetPushActivity(f.database))
	f.router.Delete("/me/sessions/current/push/activities/{threadID}", RemovePushActivity(f.database))
	if web {
		t.Setenv("MISTY_PERSONAL_LIBRARY", "1")
		library, err := NewSpaceArtifactService(f.database, store)
		if err != nil {
			t.Fatal(err)
		}
		library.MountPersonalLibrary(f.router, "")
		f.router.Get("/spaces/{spaceID}/artifacts", library.ListArtifacts())
		f.router.Get("/spaces/{spaceID}/artifacts/{artifactID}", library.GetArtifact())
		f.router.Get("/spaces/{spaceID}/artifacts/{artifactID}/content", library.ArtifactContent())
		f.router.Get("/me/space-agents", spaces.MySpaceAgents())
		f.router.Get("/spaces/{spaceID}/channel-categories", spaces.ChannelCategories())
		f.router.Post(pattern+"/comments", service.Comments())
	}
	router := chi.NewRouter()
	router.Mount("/v1", f.router)
	addr := "127.0.0.1:5176"
	if web {
		addr = "127.0.0.1:0"
	}
	listen, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: router, ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(listen)
	defer server.Close()
	f.base = "http://" + listen.Addr().String() + "/v1"
	if _, err = f.database.HelloAccountDevice(ctx, user, "", db.AccountDevice{ID: hostTestLaptop, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	laptop := testkit.NewDeviceSession(t, f.database, f.owner, "Studio", hostTestLaptop)
	stop := f.startHost(binary, laptop)
	defer stop()

	if web {
		f.browserJourney(router, laptop, channels[0], thread)
		return
	}
	t.Logf("Local-only QA server ready. Open misty://space/%s/c/%s/t/%s", space, channel, thread)
	deadline := time.Now().Add(9 * time.Minute)
	for time.Now().Before(deadline) {
		rows, err := f.database.AgentThreadMessages(ctx, user, space, channel, thread, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Kind == "agent" && strings.Contains(string(row.Body), "Approved once") {
				t.Log("Phone approval confirmed by server. Keeping the fixture available for 30 seconds.")
				time.Sleep(30 * time.Second)
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatal("No phone-approved reply before timeout")
}
