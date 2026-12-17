package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

// Separate services and WebSockets force terminal traffic through the real
// host_control PostgreSQL notification channel, including the envelope limit.
func pairedService(t *testing.T, f backgroundFixture) (*RealtimeService, backgroundFixture) {
	t.Helper()
	s := NewRealtimeService(f.database, f.database.DSN)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	router := chi.NewRouter()
	router.Use(accounts.SessionMiddleware)
	router.Post("/me/sessions/host", StartHostSession(f.database))
	router.Post("/realtime/tickets", s.Ticket())
	router.Get("/realtime", s.Connect())
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	if !strings.HasPrefix(server.URL, "http://127.0.0.1:") {
		t.Fatal("expected a loopback server")
	}
	f.base = server.URL
	return s, f
}

func startPairedHost(t *testing.T, f backgroundFixture, laptop, viewer testkit.BoundSession) (io.Writer, string) {
	t.Helper()
	tmp, err := os.MkdirTemp("/tmp", "paired-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	home, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(home, ".misty"), 0700); err != nil {
		t.Fatal(err)
	}
	for env, name := range map[string]string{"MISTY_TEST_HOST_BIN": "test-host", "MISTY_TEST_TUI_BIN": "misty-tui"} {
		src, err := os.Open(os.Getenv(env))
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.OpenFile(filepath.Join(home, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(dst, src)
		_ = src.Close()
		if closeErr := dst.Close(); err != nil || closeErr != nil {
			t.Fatalf("copy %s: %v %v", name, err, closeErr)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, filepath.Join(home, "test-host"), "--ignored", "--exact", "remote_control::tests::server::authenticated_server", "--nocapture")
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "TMPDIR=" + home, "MISTY_DATA_ROOT=" + home, "MISTY_TEST_PAIRED_HOME=" + home,
		"PATH=/usr/bin:/bin", "SHELL=/bin/sh", "NO_PROXY=*", "MISTY_FIXTURE_URL=" + f.base,
		"MISTY_FIXTURE_USER=" + f.owner, "MISTY_FIXTURE_VIEWER=" + hostTestPhone,
		"MISTY_FIXTURE_JKT=" + viewer.Key.Thumbprint(),
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = fmt.Fprintln(in, "stop")
		_ = in.Close()
		_, _ = io.Copy(io.Discard, out)
		if err := cmd.Wait(); err != nil {
			t.Errorf("paired host: %v", err)
		}
	})
	scan := bufio.NewScanner(out)
	read := func(prefix string) string {
		for scan.Scan() {
			if v, ok := strings.CutPrefix(scan.Text(), prefix); ok {
				return v
			}
		}
		t.Fatalf("no %s from paired host", prefix)
		return ""
	}
	proof := read("HOST_PROOF ")
	tokens := f.request(laptop, http.MethodPost, "/me/sessions/host", map[string]string{"proof": proof}, 201)
	if err = json.NewEncoder(in).Encode(tokens); err != nil {
		t.Fatal(err)
	}
	return in, read("HOST_PROJECT ")
}

func waitPairedHost(t *testing.T, f backgroundFixture, s *RealtimeService, previous string) *RealtimeClient {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		target, err := f.database.HostControlTarget(t.Context(), f.owner, hostTestLaptop)
		if err != nil {
			t.Fatal(err)
		}
		if target.RemoteControl && len(target.Connections) == 1 && target.Connections[0] != previous {
			if client := s.localConnection(target.Connections[0]); client != nil {
				return client
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatal("no paired host presence")
	return nil
}

type pairedViewer struct {
	t                 *testing.T
	socket            *websocket.Conn
	key               *testkit.ProofKey
	terminal, stream  string
	next, cursor      uint64
	part, parts, wire int
	snapshot          bool
	bytes.Buffer
}

func newPairedViewer(t *testing.T, f backgroundFixture, viewer testkit.BoundSession) *pairedViewer {
	t.Helper()
	ticket := f.request(viewer, http.MethodPost, "/realtime/tickets", map[string]any{}, 201)["ticket"].(string)
	headers := http.Header{}
	headers.Set("DPoP", viewer.Key.ProofFor("GET", f.base+"/realtime", ""))
	address := "ws" + strings.TrimPrefix(f.base, "http") + "/realtime?live=1&ticket=" + ticket
	socket, _, err := websocket.DefaultDialer.Dial(address, headers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	if err = socket.SetReadDeadline(time.Now().Add(55 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var first hostFrame
	if err = socket.ReadJSON(&first); err != nil || first.Type != "replay" {
		t.Fatalf("viewer replay: %v", err)
	}
	return &pairedViewer{t: t, socket: socket, key: viewer.Key}
}

func (p *pairedViewer) read() hostFrame {
	p.t.Helper()
	var frame hostFrame
	if err := p.socket.ReadJSON(&frame); err != nil {
		p.t.Fatalf("viewer read: %v, %d bytes at seq %d", err, p.Len(), p.next)
	}
	if frame.Type != "host.stream" {
		return frame
	}
	if frame.StreamID != p.stream || frame.Seq == nil || *frame.Seq != p.next {
		p.t.Fatal("wrong stream or non-consecutive frame")
	}
	p.next++
	var event struct {
		ID, Event   string
		Data        []byte
		Offset      uint64 `json:"terminal_seq"`
		Part, Parts int
	}
	if err := json.Unmarshal(frame.Data, &event); err != nil || event.ID != p.terminal {
		p.t.Fatalf("wrong terminal or invalid event: %v", err)
	}
	switch event.Event {
	case "snapshot":
		if p.snapshot || event.Part != p.part || (p.part > 0 && (p.parts != event.Parts || p.cursor != event.Offset)) {
			p.t.Fatal("invalid snapshot fragment")
		}
		p.cursor = event.Offset
		p.part++
		p.parts = event.Parts
		p.wire += len(frame.Data)
		p.snapshot = p.part >= p.parts
	case "output":
		if !p.snapshot || p.cursor != event.Offset {
			p.t.Fatal("non-contiguous output")
		}
		p.cursor += uint64(len(event.Data))
	case "state":
		return frame
	default:
		p.t.Fatalf("unexpected terminal event %s", event.Event)
	}
	if len(event.Data) > 4096 {
		p.t.Fatal("oversized terminal fragment")
	}
	p.Write(event.Data)
	return frame
}

func (p *pairedViewer) call(op string, args map[string]any, wantError string) map[string]any {
	p.t.Helper()
	payload, err := json.Marshal(args)
	if err != nil {
		p.t.Fatal(err)
	}
	req := security.HostRequest{RequestID: hostTestID("req"), Target: hostTestLaptop, Op: "terminal." + op, Args: payload}
	message := map[string]any{"type": "host.request", "target_device_id": req.Target, "request_id": req.RequestID, "op": req.Op, "args": args, "proof": p.key.HostProof(req)}
	if err = p.socket.WriteJSON(message); err != nil {
		p.t.Fatal(err)
	}
	for {
		answer := p.read()
		if answer.Type == "host.stream_close" || answer.Type == "host.unavailable" {
			p.t.Fatalf("%s: %s", op, answer.Type)
		}
		if answer.Type != "host.answer" {
			continue
		}
		code := ""
		if answer.Error != nil {
			code = answer.Error.Code
		}
		if answer.RequestID != req.RequestID || answer.OK == nil || *answer.OK != (wantError == "") || code != wantError {
			p.t.Fatalf("%s: error %q, wanted %q", op, code, wantError)
		}
		if wantError != "" {
			return nil
		}
		var result map[string]any
		if err = json.Unmarshal(answer.Result, &result); err != nil {
			p.t.Fatal(err)
		}
		if op == "attach" {
			if answer.StreamID == "" || result["id"] != p.terminal {
				p.t.Fatal("expected matching stream")
			}
			p.stream = answer.StreamID
			p.next, p.part, p.parts, p.wire, p.snapshot = 1, 0, 0, 0, false
			p.Reset()
		}
		return result
	}
}

func (p *pairedViewer) until(marker string) {
	p.t.Helper()
	for !p.snapshot || !bytes.Contains(p.Bytes(), []byte(marker)) || p.Len() < 1024 {
		if p.read().Type == "host.stream_close" {
			p.t.Fatal("stream closed before expected marker")
		}
	}
}

func TestPairedHerdrThroughPostgres(t *testing.T) {
	if os.Getenv("MISTY_QA_PAIRED") != "1" {
		t.Skip("run scripts/test-paired-herdr.sh")
	}
	dbName := os.Getenv("TEST_DB_NAME")
	if !strings.HasPrefix(dbName, "misty_paired_") || !strings.HasSuffix(dbName, "_test") || dbName != os.Getenv("PGDATABASE") ||
		os.Getenv("TEST_DB_HOST") != "127.0.0.1" || os.Getenv("TEST_DB_PORT") != os.Getenv("PGPORT") || os.Getenv("MISTY_TEST_HOST_BIN") == "" || os.Getenv("MISTY_TEST_TUI_BIN") == "" {
		t.Fatal("expected a disposable loopback database and both worker fixtures")
	}
	f := backgroundFixture{spaceRouteFixture: newSpaceRouteFixture(t)}
	ctx := t.Context()
	for id, name := range map[string]string{hostTestLaptop: "Studio", hostTestPhone: "Viewer"} {
		if _, err := f.database.HelloAccountDevice(ctx, f.owner, "", db.AccountDevice{ID: id, Name: name, Platform: "macos"}); err != nil {
			t.Fatal(err)
		}
	}
	laptop := testkit.NewDeviceSession(t, f.database, f.owner, "Studio", hostTestLaptop)
	viewer := testkit.NewDeviceSession(t, f.database, f.owner, "Viewer", hostTestPhone)
	hostRT, hostAPI := pairedService(t, f)
	viewRT, viewAPI := pairedService(t, f)
	if viewRT.instanceID == hostRT.instanceID {
		t.Fatal("expected distinct relay instances")
	}
	control, folder := startPairedHost(t, hostAPI, laptop, viewer)
	host := waitPairedHost(t, f, hostRT, "")
	p := newPairedViewer(t, viewAPI, viewer)
	list := map[string]any{"scope": "personal"}
	p.call("list", list, "two_factor_required")
	if err := f.database.StartSecondFactor(ctx, f.owner, []byte("test-sealed-factor")); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UseSecondFactorStep(ctx, f.owner, 1, true, nil); err != nil {
		t.Fatal(err)
	}
	if checkout := os.Getenv("MISTY_TEST_PAIRED_RENDERER"); checkout != "" {
		_ = p.socket.Close()
		runPairedRenderer(t, checkout, viewAPI, viewer, host, control, folder)
		return
	}
	inventory := p.call("list", list, "")
	folders := inventory["folders"].([]any)
	if len(folders) != 1 || folders[0] != folder || inventory["herdr"] != true {
		t.Fatal("expected one approved Herdr project")
	}
	p.call("open", map[string]any{"scope": "personal", "folder": filepath.Dir(folder), "kind": "herdr"}, "denied")
	opened := p.call("open", map[string]any{"scope": "personal", "folder": folder, "kind": "herdr", "cols": 372, "rows": 238}, "")
	p.terminal = opened["id"].(string)
	id := p.terminal
	attach := map[string]any{"id": id, "snapshot_chunks": true}
	resize := map[string]any{"id": id, "cols": 380, "rows": 240}
	p.call("attach", attach, "")
	p.until("\x1b[?1049h")
	p.call("resize", resize, "")
	stripe := strings.Repeat("\\033[31mA\\033[32mB", 36)
	input := "token=ALIVE; i=0; while [ $i -lt 210 ]; do for j in 1 2 3 4; do printf '" + stripe + "'; done; printf '\\033[m%d\\n' \"$i\"; i=$((i+1)); done; printf 'READY_%s\\n' \"$token\"\r"
	p.call("input", map[string]any{"id": id, "data": input}, "")
	p.until("READY_ALIVE")
	prev := p.stream
	if err := host.conn.Close(); err != nil {
		t.Fatal(err)
	}
	for p.read().Type != "host.stream_close" {
	}
	waitPairedHost(t, f, hostRT, host.ConnectionID)
	inventory = p.call("list", list, "")
	sessions := inventory["terminals"].([]any)
	if len(sessions) != 1 || sessions[0].(map[string]any)["id"] != id {
		t.Fatal("lost existing terminal on host reconnect")
	}
	p.call("resize", resize, "denied")
	p.call("input", map[string]any{"id": id, "data": "\f"}, "denied")
	p.call("attach", attach, "")
	if p.stream == prev {
		t.Fatal("stale stream")
	}
	p.until("READY_ALIVE")
	if p.parts < 2 || p.wire <= hostStreamBurst {
		t.Fatalf("expected a large reconnect snapshot, got %d bytes", p.wire)
	}
	t.Logf("Restored %d bytes in %d snapshot parts, %d bytes against relay budget", p.Len(), p.parts, p.wire)
	p.call("input", map[string]any{"id": id, "data": "printf 'AGAIN_%s\\n' \"$token\"\r"}, "")
	p.until("AGAIN_ALIVE")
	if _, err := fmt.Fprintln(control, "revoke"); err != nil {
		t.Fatal(err)
	}
	for p.read().Type != "host.stream_close" {
	}
	if bytes.Contains(p.Bytes(), []byte("AFTER_REVOKE")) {
		t.Fatal("revoked viewer saw terminal output")
	}
	for _, op := range []string{"attach", "input", "resize", "close"} {
		p.call(op, map[string]any{"id": id}, "device_key_changed")
	}
}
