// Package computers drives a real computer through the whole server: it signs in by code, allows a folder, and an
// agent on it works for the owner's other device.
package computers

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

// computerEnv holds the command that runs a shell script on the computer, such as "docker exec -i <container> sh -s".
// localhost must lead from there to this server. misty/tasks/linux_computer.sh sets all of it up.
const computerEnv = "MISTY_TEST_COMPUTER"

var signInCode = regexp.MustCompile(`(?m)^\s+([A-Z0-9]{4}-[A-Z0-9]{4})\s*$`)

type computer struct {
	t       *testing.T
	command []string
}

func (c computer) try(script string) (string, error) {
	command := exec.CommandContext(c.t.Context(), c.command[0], c.command[1:]...)
	command.Stdin = strings.NewReader(script)
	out, err := command.CombinedOutput()
	return string(out), err
}

func (c computer) run(script string) string {
	c.t.Helper()
	out, err := c.try(script)
	if err != nil {
		c.t.Fatalf("%s\n%v: %s", script, err, out)
	}
	return out
}

// until runs script until its output has want.
func (c computer) until(script, want string) string {
	c.t.Helper()
	out := ""
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		if out, _ = c.try(script); strings.Contains(out, want) {
			return out
		}
	}
	c.t.Fatalf("%q never came: %s", want, out)
	return ""
}

type answer struct {
	OK     bool           `json:"ok"`
	Result map[string]any `json:"result"`
	Error  struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func newID() string { return "req_" + strings.ReplaceAll(uuid.NewString(), "-", "") }

func ask(t *testing.T, base string, from *apitest.Person, device, op string, args any) answer {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	from.Do(http.MethodPost, "/v1/realtime/tickets", map[string]any{}).Want(http.StatusCreated).Decode(&ticket)
	said, _ := json.Marshal(testkit.AskComputer(t, base, ticket.Ticket, from.Key, newID(), device, op, compact.Bytes()))
	var got answer
	if err := json.Unmarshal(said, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAnAgentOnAnotherComputerWorksForItsOwner(t *testing.T) {
	command := strings.Fields(os.Getenv(computerEnv))
	if len(command) == 0 {
		t.Skip("needs a computer; run tasks/linux_computer.sh in misty")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	address := "http://localhost:" + port
	t.Setenv("MISTY_PUBLIC_API_URL", address+"/v1")
	s := apitest.Start(t)
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: s.Router}}
	server.Start()
	defer server.Close()

	ana, mallory := s.Person("ana"), s.Person("mallory")
	linux := computer{t: t, command: command}
	host := "$MISTY_AGENTS host "

	linux.run("mkdir -p ~/project && cd ~/project && git init -q . && (" + host +
		"sign-in --server " + address + " --name 'Linux box' --without-terminal > ~/sign-in.log 2>&1 &)")
	shown := signInCode.FindStringSubmatch(linux.until("cat ~/sign-in.log", "Waiting for your answer"))
	if shown == nil {
		t.Fatalf("no code: %s", linux.run("cat ~/sign-in.log"))
	}
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": shown[1]}).Want(http.StatusNoContent)
	linux.until("cat ~/sign-in.log", `This computer is "Linux box"`)
	start := "(nohup " + host + "run --without-terminal > ~/host.log 2>&1 &)"
	linux.run(start)
	linux.until(host+"status --without-terminal", "running, connected")
	device := strings.TrimSpace(linux.run(`find ~/.misty -name computer.json -exec sed -n 's/.*"device_id": *"\([^"]*\)".*/\1/p' {} +`))

	refused := func(from *apitest.Person, op string, args any, want string) {
		t.Helper()
		if got := ask(t, address, from, device, op, args); got.OK || got.Error.Code != want {
			t.Fatalf("%s = %+v, want %s", op, got, want)
		}
	}
	refused(ana, "status.get", map[string]any{}, "off")
	linux.run(host + "remote-control on --without-terminal")
	project := strings.TrimSpace(linux.run("cd ~/project && pwd -P"))
	turn := map[string]any{"provider": "claude", "session": "sess_linux_1", "prompt": "Say hello from Linux",
		"location": project, "client_message_id": "msg_1"}
	refused(ana, "remote.turn.start", turn, "two_factor_required")
	if err := s.Database.StartSecondFactor(t.Context(), ana.ID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if err := s.Database.UseSecondFactorStep(t.Context(), ana.ID, 1, true, nil); err != nil {
		t.Fatal(err)
	}
	// The computer must allow the folder itself.
	if got := ask(t, address, ana, device, "remote.turn.start", turn); got.OK {
		t.Fatalf("an agent worked in a folder nobody allowed: %+v", got)
	}
	linux.run(host + `folder allow ~/project --without-terminal`)
	if got := ask(t, address, mallory, device, "status.get", map[string]any{}); got.OK {
		t.Fatal("someone else reached the computer")
	}

	if got := ask(t, address, ana, device, "providers.probe", map[string]any{"refresh": true}); !got.OK {
		t.Fatalf("the computer's agents: %+v", got.Error)
	}
	if got := ask(t, address, ana, device, "remote.turn.start", turn); !got.OK || got.Result["accepted"] != true {
		t.Fatalf("the run didn't start: %+v", got)
	}
	linux.until("cat ~/project/heard.log", "Say hello from Linux")
	linux.until("cat ~/project/answer.txt", "Linux")

	// While the computer is off, a message waits for it and a direct request is refused for good.
	linux.run(host + "stop --without-terminal")
	turn["client_message_id"], turn["prompt"] = "msg_2", "Never say this"
	refused(ana, "remote.turn.start", turn, "asleep")
	if _, err := s.Database.UpsertOwnerAgentSession(t.Context(), ana.ID, db.PutOwnerAgentSessionInput{
		ID: "sess_linux_2", WorkspaceID: "w1", DeviceID: device, EngineID: "claude", Title: "Linux",
	}); err != nil {
		t.Fatal(err)
	}
	waiting, _ := json.Marshal(map[string]string{"session": "sess_linux_2", "text": "Say it once you wake", "provider": "claude",
		"location": project})
	id := newID()
	ana.Do(http.MethodPost, "/v1/me/queued-messages", map[string]any{
		"id": id, "target_device_id": device, "op": db.OpConversationMessage, "args": string(waiting),
		"proof": ana.Key.HostProof(security.HostRequest{RequestID: id, Target: device, Op: db.OpConversationMessage, Args: waiting}),
	}).Want(http.StatusAccepted)
	if heard := linux.run("cat ~/project/heard.log"); strings.Contains(heard, "once you wake") {
		t.Fatal("the message ran while the computer was off")
	}
	linux.run(start)
	heard := linux.until("cat ~/project/heard.log", "Say it once you wake")
	if strings.Contains(heard, "Never say this") || strings.Count(heard, "once you wake") != 1 {
		t.Fatalf("the agent heard %s", heard)
	}
	linux.run(host + "sign-out --without-terminal")
	if got := ask(t, address, ana, device, "status.get", map[string]any{}); got.OK {
		t.Fatal("a signed-out computer still answers")
	}
}
