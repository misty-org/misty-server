package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

type backgroundFixture struct {
	*spaceRouteFixture
	base string
}

func (f backgroundFixture) request(session testkit.BoundSession, method, path string, body any, status int) map[string]any {
	t := f.t
	t.Helper()
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, f.base+path, data)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "DPoP "+session.Access)
	req.Header.Set("DPoP", session.Key.ProofFor(method, f.base+path, session.Access))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("%s %s returned %s", method, path, res.Status)
	}
	var result map[string]any
	if err = json.NewDecoder(res.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func (f backgroundFixture) phone() testkit.BoundSession {
	return f.phoneFor(f.owner, hostTestPhone)
}

func (f backgroundFixture) phoneFor(userID, deviceID string) testkit.BoundSession {
	t := f.t
	key := testkit.NewProofKey()
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour)
	access, err := signer.Mint(userID, sid, "access", key.Thumbprint(), expiry)
	if err != nil {
		t.Fatal(err)
	}
	err = f.database.CreateBoundSession(t.Context(), db.NewSession{
		SessionHash: security.HashToken(sid), RefreshHash: security.HashToken(sid + "r"), UserID: userID,
		JKT: key.Thumbprint(), Name: "Fixture phone", Client: db.SessionClientPhone, Platform: "ios", DeviceID: deviceID, Expires: expiry,
	}, db.SignInAlerts{})
	if err != nil {
		t.Fatal(err)
	}
	return testkit.BoundSession{UserID: userID, SID: sid, Access: access, Key: key}
}

// Bootstrap via the real host proof and session exchange. No credentials or
// CLI state from the developer's computer are inherited by the host process.
func (f backgroundFixture) startHost(binary string, laptop testkit.BoundSession) func() {
	t := f.t
	dir, err := os.MkdirTemp("/tmp", "misty-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	const provider = `#!/bin/sh
case "$*" in *"auth status"*) echo '{"loggedIn":true}';exit 0;; esac
test -z "$MISTY_HOST_TOKEN$MISTY_HOST_API" || exit 21
read line || exit 22
echo '{"type":"system","subtype":"init","session_id":"fixture-private-id","model":"haiku","tools":[],"mcp_servers":[]}'
case "$*" in
    *"--resume"*|*approved-private-document*) exit 25 ;;
    *"Scout-private-instructions"*"--tools  --no-session-persistence"*)
       case "$line" in
         *approved-private-document*|*"Approved once"*|*"Selected brief"*) exit 27 ;;
         *private-request*) ;;
         *) exit 28 ;;
       esac
       echo '{"type":"result","subtype":"success","is_error":false,"result":"Scout private reply","session_id":"personal-private","usage":{"input_tokens":1,"output_tokens":1}}'
       cat >/dev/null
       exit 0;;
    *"Summarize the selected document"*"--tools  --no-session-persistence"*)
       case "$line" in *approved-private-document*) ;; *) exit 26 ;; esac
       echo '{"type":"result","subtype":"success","is_error":false,"result":"Selected brief summarized","session_id":"protected-private","usage":{"input_tokens":1,"output_tokens":1}}'
       cat >/dev/null
       exit 0;;
    *"--tools  --no-session-persistence"*)
       case "$line" in
         *approved-private-document*|*"Approved once"*|*"Selected brief"*|*unselected-mention-history*|*private-request*) exit 29 ;;
         *question-in-channel*chosen-context*) ;;
         *) exit 30 ;;
       esac
       echo '{"type":"result","subtype":"success","is_error":false,"result":"Text reply","session_id":"mention-private","usage":{"input_tokens":1,"output_tokens":1}}'
       cat >/dev/null
       exit 0;;
esac
echo '{"type":"control_request","request_id":"req-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"echo hi"},"tool_use_id":"toolu_1","display_name":"Bash"}}'
read answer || exit 23
case "$answer" in *allow*) ;; *) exit 24;; esac
case "$line" in
  *"Check files from my phone"*)
    echo '{"type":"result","subtype":"success","is_error":false,"result":"The file check is complete.","session_id":"fixture-private-id","usage":{"input_tokens":1,"output_tokens":1}}'
    cat >/dev/null
    exit 0;;
esac
echo '{"type":"result","subtype":"success","is_error":false,"result":"Approved once","session_id":"fixture-private-id","usage":{"input_tokens":1,"output_tokens":1}}'
cat >/dev/null
`
	for name, script := range map[string]string{"claude": provider, "codex": "#!/bin/sh\nexit 1\n"} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	cmd := exec.CommandContext(ctx, binary, "--ignored", "--exact", "tests::go_background_host_contract", "--nocapture")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=/tmp", "MISTY_DATA_ROOT=" + dir, "PATH=" + dir + ":/usr/bin:/bin", "MISTY_FIXTURE_URL=" + f.base, "MISTY_FIXTURE_USER=" + f.owner}
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	finished := false
	t.Cleanup(func() {
		cancel()
		_ = input.Close()
		if !finished {
			_ = cmd.Wait()
		}
	})
	scanner := bufio.NewScanner(output)
	expect := func(prefix string) string {
		for scanner.Scan() {
			if value, ok := strings.CutPrefix(scanner.Text(), prefix); ok {
				return value
			}
		}
		t.Fatalf("host stopped before %s", prefix)
		return ""
	}
	proof := expect("HOST_PROOF ")
	tokens := f.request(laptop, "POST", "/me/sessions/host", map[string]string{"proof": proof}, 201)
	if err = json.NewEncoder(input).Encode(tokens); err != nil {
		t.Fatal(err)
	}
	expect("HOST_NO_DESKTOP")
	return func() {
		if finished {
			return
		}
		fmt.Fprintln(input, "stop")
		_, _ = io.Copy(io.Discard, output)
		err := cmd.Wait()
		finished = true
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (f backgroundFixture) mountBackgroundRoutes(service *AgentThreadService, spaces *SpacesService) {
	const pattern = "/spaces/{spaceID}/conversations/{conversationID}/agent-threads/{threadID}"
	f.router.Post("/me/sessions/host", StartHostSession(f.database))
	f.router.Post("/realtime/tickets", service.realtime.Ticket())
	f.router.Get("/realtime", service.realtime.Connect())
	f.router.Get("/spaces/{spaceID}/conversations", spaces.Conversations())
	f.router.Get("/spaces/{spaceID}/agents", spaces.SpaceAgents())

	f.router.Post(pattern+"/messages", service.Messages())
	f.router.Post("/spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/agent-runs", service.MentionAgent())
	f.router.Post("/spaces/{spaceID}/messages/{messageID}/agent-runs", service.MentionAgent())
	f.router.Get(pattern+"/messages", service.Messages())
	f.router.Post(pattern+"/queue/{entryID}/claim", service.Claim())
	f.router.Post(pattern+"/turns", service.Turns())
	f.router.Patch(pattern+"/turns/{messageID}", service.Turns())
	f.router.Post(pattern+"/release", service.Release())
	f.router.Get(pattern+"/session", service.Session())
	f.router.Put(pattern+"/session", service.Session())
	f.router.Get(pattern+"/folder", service.Folder())
	f.router.Put(pattern+"/folder", service.Folder())
	f.router.Post(pattern+"/chunks/missing", service.MissingChunks())
	f.router.Post(pattern+"/environment/resolve", service.ResolveEnvironment())
	f.router.Get(pattern+"/environment", service.Environment())
	f.router.Put(pattern+"/environment", service.Environment())
}
