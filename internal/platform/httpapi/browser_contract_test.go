package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

// MISTY_QA_WEB=1 scripts/test-background-host.sh runs the production client
// bundles in clean WebKit and Chromium contexts against one disposable DB.
func TestBrowserHostContract(t *testing.T) {
	binary := os.Getenv("MISTY_TEST_HOST_BIN")
	if binary == "" || os.Getenv("MISTY_QA_WEB") != "1" {
		t.Skip("requires the isolated background-host fixture")
	}
	for _, phase := range []string{"closed", "closeWhileWaiting"} {
		t.Run(phase, func(t *testing.T) {
			t.Setenv("MISTY_QA_PHASE", phase)
			runClientHostContract(t, binary, true)
		})
	}
}

// Browser tests have no Tauri keychain. Bind each local bridge to a fresh
// device session and only sign requests for this test's own router. The
// browser never receives a private key, bearer token or real account.
func (f backgroundFixture) clientBridge(router http.Handler, session testkit.BoundSession) string {
	token, err := security.GenerateSecureToken()
	if err != nil {
		f.t.Fatal(err)
	}
	base, err := url.Parse(f.base)
	if err != nil {
		f.t.Fatal(err)
	}
	prefix := "/" + token
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix+"/v1/") {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		r.URL.RawPath = ""
		r.RequestURI = r.URL.RequestURI()
		r.Host = base.Host
		r.Header.Del("Origin")
		r.Header.Del("Authorization")
		access := session.Access
		if r.URL.Path == "/v1/realtime" {
			access = ""
		} else {
			r.Header.Set("Authorization", "DPoP "+access)
		}
		r.Header.Set("DPoP", session.Key.ProofFor(r.Method, base.Scheme+"://"+base.Host+r.URL.EscapedPath(), access))
		router.ServeHTTP(w, r)
	}))
	f.t.Cleanup(server.Close)
	return server.URL + prefix
}

func (f backgroundFixture) browserJourney(router http.Handler, laptop testkit.BoundSession, channel db.SpaceConversation, thread string) {
	t := f.t
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	phone := f.phone()
	observer := f.phoneFor(f.member, "dev_00000002-0000-4000-8000-000000000000")
	space := f.space.ID
	deadline := time.Now().Add(12 * time.Second)
	for {
		devices, err := f.database.ChannelDevices(ctx, f.owner, space, channel.ID)
		if err != nil {
			t.Fatal(err)
		}
		ready := false
		for _, d := range devices.Devices {
			if d.ID == hostTestLaptop && d.Ready {
				ready = true
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background host did not become ready")
		}
		time.Sleep(60 * time.Millisecond)
	}
	input, err := json.Marshal(map[string]string{
		"phase": os.Getenv("MISTY_QA_PHASE"),
		"phone": f.clientBridge(router, phone), "desktop": f.clientBridge(router, laptop),
		"observer": f.clientBridge(router, observer), "owner": f.owner, "member": f.member,
		"space": space, "channel": channel.ID, "name": channel.Title, "thread": thread,
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "node", "tests/mobile-geometry/host_journey.cjs")
	cmd.Dir = filepath.Clean(os.Getenv("MISTY_CHECKOUT"))
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "MISTY_QA_BUNDLES", "MISTY_QA_EVIDENCE", "MISTY_BROWSER_TRACE", "PLAYWRIGHT_BROWSERS_PATH"} {
		if val, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+val)
		}
	}
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if err = cmd.Run(); err != nil {
		t.Fatalf("browser journey: %v", err)
	}
	for _, user := range []string{f.owner, f.member} {
		rows, err := f.database.AgentThreadMessages(ctx, user, space, channel.ID, thread, 0, 20)
		if err != nil || len(rows) != 2 {
			t.Fatalf("expected one prompt and response, got %d: %v", len(rows), err)
		}
		var seen bool
		for _, row := range rows {
			if row.Kind != "agent" {
				continue
			}
			seen = true
			if !bytes.Contains(row.Body, []byte("The file check is complete.")) || bytes.Contains(row.Body, []byte("fixture-private-id")) {
				t.Fatal("unexpected result or leaked provider session")
			}
			if user == f.owner {
				if len(row.AnswerStatuses) != 1 || row.AnswerStatuses[0].State != "delivered" || row.AnswerStatuses[0].ActorID != f.owner || row.AnswerStatuses[0].Outcome != "allow_once" || len(row.AnswerStatuses[0].Decision) != 0 {
					t.Fatal("missing unique delivered receipt")
				}
			} else if len(row.AnswerStatuses) != 0 {
				t.Fatal("observer received private receipt")
			}
		}
		if !seen {
			t.Fatal("missing result")
		}
		page, err := f.database.Artifacts(ctx, user, space, db.ArtifactFilter{})
		if err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].CurrentVersion != 1 {
			t.Fatalf("expected one visible Library version: %v", err)
		}
	}
	t.Logf("verified phone to Desktop. space=%s channel=%s thread=%s", space, channel.ID, thread)
}
