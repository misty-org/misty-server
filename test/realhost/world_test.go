// Package realhost runs the real background program (`misty-agents`) against the real server and database. Only the
// agent's own program is a stand-in, so no model runs and nothing costs money. scripts/test-real-host.sh starts it.
package realhost

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

// device is one of a person's devices with its own keys.
type device struct {
	testkit.BoundSession
	id, name, platform string
	background         *testkit.ProofKey
}

// world is one person with a computer that runs the background program, a phone and a Space.
type world struct {
	*testing.T
	server      *apitest.Server
	base        string
	door        *door
	person      *apitest.Person
	mac, phone  *device
	space       string
	dir, folder string
	brain       *brain
	app         *appLink
	host        *exec.Cmd
	ended       chan struct{}
	socket      string
	session     string
	log         *os.File
	linked      map[string]string
}

var programs = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("/tmp", "misty-real-bin-")
	if err != nil {
		return "", err
	}
	// The background program trusts only programs beside it, so all of them go into one folder.
	for _, command := range [][]string{
		{"cp", config.Getenv("MISTY_REAL_HOST"), filepath.Join(dir, "misty-agents")},
		{"go", "build", "-o", filepath.Join(dir, "app-link"), "./applink"},
		{"go", "build", "-o", filepath.Join(dir, "agents", "claude"), "./agentcli"},
	} {
		if out, err := exec.Command(command[0], command[1:]...).CombinedOutput(); err != nil {
			return dir, fmt.Errorf("%s: %s", err, out)
		}
	}
	return dir, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if config.Getenv("MISTY_REAL_HOST") != "" {
		if dir, _ := programs(); dir != "" {
			_ = os.RemoveAll(dir)
		}
	}
	os.Exit(code)
}

func startServer(t *testing.T) (*apitest.Server, string, *door) {
	t.Helper()
	if config.Getenv("MISTY_REAL_HOST") == "" {
		t.Skip("run by scripts/test-real-host.sh")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + listener.Addr().String() + "/v1"
	t.Setenv("MISTY_PUBLIC_API_URL", base)
	server := apitest.Start(t)
	if err := server.Realtime.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Realtime.Close() })
	go (&app.SharedWorkspaceWorker{Database: server.Database}).Run(t.Context())
	gate := &door{to: server.Router}
	front := &httptest.Server{Listener: listener, Config: &http.Server{Handler: gate}}
	front.Start()
	t.Cleanup(front.Close)
	t.Cleanup(func() { gate.check(t) })
	return server, base, gate
}

func newWorld(t *testing.T) *world {
	t.Helper()
	server, base, door := startServer(t)
	return joinWorld(t, server, base, door, "owner")
}

func joinWorld(t *testing.T, server *apitest.Server, base string, door *door, name string) *world {
	t.Helper()
	w := &world{T: t, server: server, base: base, door: door, person: server.Person(name)}
	bin := w.furnish()
	w.mac = w.addDevice("Mac", "macos")
	w.phone = w.addDevice("Phone", "ios")
	w.space = w.person.Space("Work")
	w.turnOn(bin)
	return w
}

// another is a second computer of the same person, confirmed on the first. It has agents and folders of its own, and its
// owner said in its own Settings that the first is theirs.
func (w *world) another(name string) *world {
	w.Helper()
	next := &world{T: w.T, server: w.server, base: w.base, door: w.door, person: w.person, mac: w.mac, phone: w.phone, space: w.space}
	bin := next.furnish()
	next.mac = w.addDevice(name, "macos")
	next.turnOn(bin)
	next.app.must(map[string]any{"RemoteControlTrust": map[string]any{"device_id": w.mac.id,
		"user_present_jkt": w.mac.Key.Thumbprint(), "background_jkt": w.mac.background.Thumbprint()}})
	return next
}

// furnish gives a computer its folders and programs, with the stand-in agent among them.
func (w *world) furnish() (bin string) {
	w.Helper()
	t := w.T
	bin, err := programs()
	if err != nil {
		t.Fatal(err)
	}
	w.brain, w.linked = newBrain(t), map[string]string{}
	if w.dir, err = os.MkdirTemp("/tmp", "mr-"); err != nil {
		t.Fatal(err)
	}
	if w.dir, err = filepath.EvalSymlinks(w.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(w.dir) })
	w.folder = filepath.Join(w.dir, "project")
	agents := filepath.Join(w.dir, "agents")
	for _, dir := range []string{w.folder, agents} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.write(filepath.Join(agents, "brain.url"), w.brain.URL, 0o600)
	if out, err := exec.Command("cp", filepath.Join(bin, "agents", "claude"), agents).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, name := range []string{"codex", "gemini", "grok", "opencode", "cursor-agent", "pi", "hermes", "agy", "gh"} {
		w.write(filepath.Join(agents, name), "#!/bin/sh\nexit 1\n", 0o700)
	}
	if w.log, err = os.Create(filepath.Join(w.dir, "host.log")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			said, _ := os.ReadFile(w.log.Name())
			kept, _ := filepath.Glob(filepath.Join(filepath.Dir(w.socket), "*.log"))
			for _, path := range kept {
				raw, _ := os.ReadFile(path)
				said = append(said, raw...)
			}
			t.Logf("the background program said:\n%s", tail(string(said), 14000))
			t.Logf("jobs %v\nruns %v\nmessages %v", w.rows(`SELECT id,state,origin_kind,stop_reason FROM owner_bot_jobs WHERE owner_user_id=$1`, w.person.ID),
				w.rows(`SELECT id,kind,state,parent_run_id,stopped_at FROM owner_runs WHERE owner_user_id=$1`, w.person.ID),
				w.rows(`SELECT id,op,state,refusal FROM owner_queued_messages WHERE owner_user_id=$1`, w.person.ID))
		}
	})
	return bin
}

// turnOn starts Misty on the computer and signs its owner in.
func (w *world) turnOn(bin string) {
	w.Helper()
	address, _ := url.Parse(w.base)
	digest := sha256.Sum256([]byte("http://" + address.Host + "\n" + w.person.ID))
	w.session = fmt.Sprintf("a-%x", digest[:8])
	w.socket = filepath.Join(w.dir, ".misty", "shared", "host", "dev-real", w.session, "host.sock")
	w.app = startLink(w.T, filepath.Join(bin, "app-link"), w.env())
	w.startHost()
	w.app.connect(w.socket)
	w.signIn()
}

func tail(text string, most int) string {
	if len(text) > most {
		return "…" + text[len(text)-most:]
	}
	return text
}

func (w *world) write(path, text string, mode os.FileMode) {
	w.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		w.Fatal(err)
	}
}

// addDevice signs a device in and has it confirmed the way a person does: the first one is trusted, and each later one
// is confirmed on the first with that device's own signature.
func (w *world) addDevice(name, platform string) *device {
	w.Helper()
	d := &device{id: "dev_" + uuid.NewString(), name: name, platform: platform, background: testkit.NewProofKey()}
	d.BoundSession = testkit.NewDeviceSession(w.T, w.server.Database, w.person.ID, name, d.id)
	var answer struct {
		Confirmed    bool   `json:"confirmed"`
		ShortCode    string `json:"short_code"`
		Confirmation struct {
			ID string `json:"id"`
		} `json:"confirmation"`
	}
	w.ask(d, http.MethodPost, "/me/device-confirmations/current", map[string]any{
		"device_id": d.id, "name": name, "platform": platform,
		"user_present_jkt": d.Key.Thumbprint(), "user_present_jwk": d.Key.PublicJWK(),
		"background_jkt": d.background.Thumbprint(), "background_jwk": d.background.PublicJWK(),
	}, &answer)
	if answer.Confirmed {
		return d
	}
	if w.mac == nil {
		w.Fatalf("the first device isn't trusted: %+v", answer)
	}
	note := db.DeviceConfirmSignPayload(answer.Confirmation.ID, d.id, d.Key.Thumbprint(), d.background.Thumbprint())
	w.ask(w.mac, http.MethodPost, "/me/devices/confirmations/"+answer.Confirmation.ID+"/confirm", map[string]any{
		"short_code": answer.ShortCode, "signed_note": w.mac.sign(w.T, security.DomainDeviceConfirm, note, 1)}, nil)
	return d
}

func (d *device) sign(t *testing.T, domain string, payload []byte, version int64) string {
	t.Helper()
	signed, err := d.Key.SignRecord(domain, payload, version)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// send asks the server something from a device over the network, and answers the status and the text.
func (w *world) send(from *device, method, path string, body any) (int, []byte) {
	w.Helper()
	var reader io.Reader = http.NoBody
	switch body := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(body)
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			w.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(w.Context(), method, w.base+path, reader)
	if err != nil {
		w.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", uuid.NewString())
	request.Header.Set("Authorization", "DPoP "+from.Access)
	request.Header.Set("DPoP", from.Key.ProofFor(method, w.base+path, from.Access))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		w.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		w.Fatal(err)
	}
	return response.StatusCode, text
}

func (w *world) ask(from *device, method, path string, body, into any) {
	w.Helper()
	status, text := w.send(from, method, path, body)
	if status >= 300 {
		w.Fatalf("%s %s = %d %s", method, path, status, text)
	}
	if into != nil {
		if err := json.Unmarshal(text, into); err != nil {
			w.Fatalf("%s %s answered %s", method, path, text)
		}
	}
}

// env keeps Misty's programs in a folder of the test's own.
func (w *world) env() []string {
	return []string{"HOME=" + w.dir, "MISTY_DATA_ROOT=" + w.dir, "SHELL=/bin/sh", "TMPDIR=" + w.dir, "LANG=en_US.UTF-8",
		"PATH=" + filepath.Join(w.dir, "agents") + ":/usr/bin:/bin:/usr/sbin:/sbin", "MISTY_HOST_DISABLE_NOTICES=1",
		"MISTY_HOST_DISABLE_SOUND=1", "MISTY_HOST_LOG=misty_agents::host=debug,misty_agents::engine=info",
		"MISTY_MESSAGES=" + config.Getenv("MISTY_MESSAGES"),
		"RUST_MIN_STACK=" + config.Getenv("RUST_MIN_STACK")}
}

func (w *world) startHost() {
	w.Helper()
	bin, _ := programs()
	command := exec.Command(filepath.Join(bin, "misty-agents"), "host", "--session", w.session, "--channel", "dev-real")
	command.Env = w.env()
	command.Stdout, command.Stderr = w.log, w.log
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		w.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(ended)
	}()
	w.host, w.ended = command, ended
	w.Cleanup(func() {
		_ = command.Process.Kill()
		<-ended
	})
	w.until("the background program listens", func() bool {
		select {
		case <-ended:
			w.Fatal("the background program ended right away")
		default:
		}
		connection, err := net.Dial("unix", w.socket)
		if err != nil {
			return false
		}
		_ = connection.Close()
		return true
	})
}

// crash ends the background program the way a power cut does. Nothing in it gets to tidy up.
func (w *world) crash() {
	w.Helper()
	w.app.open = false
	if err := w.host.Process.Kill(); err != nil {
		w.Fatal(err)
	}
	<-w.ended
}

// restart starts it again on the same computer. It is signed in already.
func (w *world) restart() {
	w.Helper()
	w.startHost()
	w.app.connect(w.socket)
	w.online()
}

func (w *world) signIn() {
	w.Helper()
	w.app.must(map[string]any{"Settings": map[string]any{"remote_control": true, "notices": false, "sounds": false}})
	var proof struct{ Proof string }
	address := w.base + "/me/sessions/host"
	raw := w.app.must(map[string]any{"HostSession": map[string]any{"Proof": map[string]any{"method": "POST", "url": address, "nonce": nil}}})
	if err := json.Unmarshal(raw, &proof); err != nil {
		w.Fatalf("no proof: %s", raw)
	}
	var tokens struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	w.ask(w.mac, http.MethodPost, "/me/sessions/host", map[string]string{"proof": proof.Proof}, &tokens)
	w.app.must(map[string]any{"HostSession": map[string]any{"Keep": map[string]any{
		"api_base": w.base, "account": w.person.ID, "access": tokens.Access, "refresh": tokens.Refresh}}})
	w.app.must(map[string]any{"RemoteControlOwnKeys": map[string]any{
		"device_id": w.mac.id, "user_present_jkt": w.mac.Key.Thumbprint(), "background_key": w.mac.background.Secret()}})
	w.app.must(map[string]any{"RemoteControlOwnSignIn": map[string]any{"device_id": w.mac.id, "jkt": w.mac.Key.Thumbprint()}})
	w.online()
}

func (w *world) online() {
	w.Helper()
	w.until("the computer is online", func() bool {
		var state struct {
			Session struct {
				SignedIn  bool `json:"signed_in"`
				Connected bool `json:"connected"`
			}
		}
		raw, err := w.app.ask(map[string]any{"HostSession": "Status"})
		return err == nil && json.Unmarshal(raw, &state) == nil && state.Session.SignedIn && state.Session.Connected
	})
}

func (w *world) until(what string, done func() bool) {
	w.Helper()
	w.untilWithin(40*time.Second, what, done)
}

func (w *world) untilWithin(limit time.Duration, what string, done func() bool) {
	w.Helper()
	began := time.Now()
	for ; !done(); time.Sleep(20 * time.Millisecond) {
		if time.Since(began) > limit {
			w.Fatalf("never happened: %s", what)
		}
	}
	if took := time.Since(began); took > time.Second {
		w.Logf("%s after %.1f s", what, took.Seconds())
	}
}

var names atomic.Int64

func fresh(prefix string) string {
	return fmt.Sprintf("%s_%s%d", prefix, strings.ReplaceAll(uuid.NewString(), "-", "")[:12], names.Add(1))
}
