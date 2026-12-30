package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// askComputerRoute puts a host.request behind a route, so that a test can ask and wait for the answer.
func askComputerRoute(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, from, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		realtime.askComputer(w, r, &RealtimeClient{
			UserID: userID, SessionID: security.SessionPublicID(accounts.SessionID(r)),
			DeviceID: from.DeviceID, jkt: from.JKT, host: from.Client == db.SessionClientHost,
		}, chi.URLParam(r, "deviceID"))
	}
}

func (s *RealtimeService) askComputer(w http.ResponseWriter, r *http.Request, client *RealtimeClient, target string) {
	var body struct {
		RequestID string          `json:"request_id"`
		Op        string          `json:"op"`
		Args      json.RawMessage `json:"args"`
		Proof     string          `json:"proof"`
	}
	if decodeJSONUpTo(w, r, &body, 16<<10) != nil {
		return
	}
	// The server's own limits are as long as the wait, and a read that times out also ends the request's context.
	control, latest := http.NewResponseController(w), time.Now().Add(hostRequestTTL+hostAskWriteTimeout)
	_ = control.SetReadDeadline(latest)
	_ = control.SetWriteDeadline(latest)

	result, failure, err := s.ask(r.Context(), client, hostFrame{
		RequestID: body.RequestID, Target: target, Op: body.Op, Args: body.Args, Proof: body.Proof,
	})
	switch {
	case errors.Is(err, errAskerGone):
	case errors.Is(err, errAskSignedOut):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
	case err != nil:
		writeServerStopping(w)
	case failure != nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": false,
			"error": map[string]string{"code": failure.Code, "message": failure.Message}})
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		for _, part := range [][]byte{[]byte(`{"ok":true,"result":`), result, []byte("}\n")} {
			if _, err := w.Write(part); err != nil {
				return
			}
		}
	}
}

// ask sends frame as host.request does on the socket and waits for its answer. The client exists for this one request.
func (s *RealtimeService) ask(ctx context.Context, client *RealtimeClient, frame hostFrame) (json.RawMessage, *hostError, error) {
	return s.askWith(ctx, client, frame.RequestID, func() { s.hostRequest(client, frame) })
}

// askTestClient is what askComputerRoute makes of the phone's session, before the request has a connection.
func (w *hostTestWorld) askTestClient() *RealtimeClient {
	return &RealtimeClient{UserID: "ana", SessionID: "ses_http", DeviceID: hostTestPhone, jkt: w.key.jkt}
}

func (w *hostTestWorld) askTestBody(t *testing.T, op, args string) (string, []byte) {
	t.Helper()
	requestID := hostTestID("req")
	body, _ := json.Marshal(map[string]any{"request_id": requestID, "op": op, "args": json.RawMessage(args),
		"proof": w.key.proof(t, requestID, hostTestLaptop, op, []byte(args), time.Now())})
	return requestID, body
}

type askTestAnswer struct {
	status int
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *hostError      `json:"error"`
}

func (w *hostTestWorld) ask(ctx context.Context, client *RealtimeClient, body []byte) <-chan askTestAnswer {
	answered := make(chan askTestAnswer, 1)
	go func() {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(body))
		w.phoneServer.askComputer(rec, r, client, hostTestLaptop)
		answer := askTestAnswer{status: rec.Code}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		answered <- answer
	}()
	return answered
}

func askTestWait(t *testing.T, answered <-chan askTestAnswer) askTestAnswer {
	t.Helper()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(5 * time.Second):
		t.Fatal("the request got no answer")
		return askTestAnswer{}
	}
}

func (w *hostTestWorld) askCode(t *testing.T, answered <-chan askTestAnswer) string {
	t.Helper()
	answer := askTestWait(t, answered)
	if answer.status != http.StatusOK || answer.OK || answer.Error == nil {
		t.Fatalf("not a refusal: %+v", answer)
	}
	return answer.Error.Code
}

func (w *hostTestWorld) nothingLeft(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		w.phoneServer.Mu.RLock()
		connections, askers := len(w.phoneServer.connections), len(w.phoneServer.askers)
		w.phoneServer.Mu.RUnlock()
		w.phoneServer.hosts.mu.Lock()
		asked, readers := len(w.phoneServer.hosts.asked), len(w.phoneServer.hosts.readers)
		w.phoneServer.hosts.mu.Unlock()
		w.hostServer.hosts.mu.Lock()
		writers := len(w.hostServer.hosts.writers)
		w.hostServer.hosts.mu.Unlock()
		// The phone's own socket stays.
		if connections == 1 && askers+asked+readers+writers == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("left behind: %d connections, %d askers, %d asked, %d readers, %d writers", connections, askers, asked, readers, writers)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (w *hostTestWorld) stream(streamID string, seq int, data any) {
	frame, _ := json.Marshal(map[string]any{"type": "host.stream", "stream_id": streamID, "seq": seq, "data": data})
	w.hostServer.HandleClientMessage(w.host, frame)
}

func (w *hostTestWorld) answerInPieces(requestID string) string {
	streamID := hostTestID("str")
	w.answer(map[string]any{"request_id": requestID, "ok": true, "stream_id": streamID, "result": map[string]any{"in_pieces": true}})
	return streamID
}

func askTestPiece(piece, pieces int, data []byte) map[string]any {
	return map[string]any{"piece": piece, "pieces": pieces, "data": base64.StdEncoding.EncodeToString(data)}
}

func TestAnHTTPRequestReachesAComputerOnAnotherServer(t *testing.T) {
	w := newHostTestWorld(t)
	requestID, body := w.askTestBody(t, "workspace.files.list", `{"path":"/Users/ana"}`)
	answered := w.ask(t.Context(), w.askTestClient(), body)
	asked := hostTestFrame(t, w.host)
	if asked["type"] != "host.request" || asked["request_id"] != requestID || asked["op"] != "workspace.files.list" ||
		asked["from_device_id"] != hostTestPhone || asked["from_session_id"] != "ses_http" || asked["from_jkt"] != w.key.jkt ||
		asked["two_factor_verified"] != false {
		t.Fatalf("the host was asked %v", asked)
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true, "result": map[string]any{"entries": []int{1}}})
	answer := askTestWait(t, answered)
	if answer.status != http.StatusOK || !answer.OK || string(answer.Result) != `{"entries":[1]}` {
		t.Fatalf("the phone got %+v", answer)
	}
	hostTestQuiet(t, w.phone)
	w.nothingLeft(t)

	requestID, body = w.askTestBody(t, "workspace.files.change", `{}`)
	answered = w.ask(t.Context(), w.askTestClient(), body)
	hostTestFrame(t, w.host)
	w.answer(map[string]any{"request_id": requestID, "ok": false, "error": map[string]any{"code": "failed", "message": "The folder is gone"}})
	if answer := askTestWait(t, answered); answer.status != http.StatusOK || answer.OK || answer.Error == nil ||
		answer.Error.Code != "failed" || answer.Error.Message != "The folder is gone" {
		t.Fatalf("a refusal arrived as %+v", answer)
	}
	w.nothingLeft(t)
}

func TestAnHTTPAnswerInPiecesIsPutBackTogether(t *testing.T) {
	w := newHostTestWorld(t)
	requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
	answered := w.ask(t.Context(), w.askTestClient(), body)
	hostTestFrame(t, w.host)
	want, _ := json.Marshal(map[string]any{"names": strings.Repeat("é<a>", 20_000)})
	streamID := w.answerInPieces(requestID)
	pieces := (len(want) + 4095) / 4096
	for piece := range pieces {
		w.stream(streamID, piece+1, askTestPiece(piece, pieces, want[piece*4096:min(len(want), (piece+1)*4096)]))
	}
	if answer := askTestWait(t, answered); !answer.OK || !bytes.Equal(answer.Result, want) {
		t.Fatalf("%d bytes arrived as %d", len(want), len(answer.Result))
	}
	w.nothingLeft(t)
}

func TestAnHTTPAnswerInPiecesThatIsBrokenIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		send func(w *hostTestWorld, streamID string)
		want string
	}{
		"a missing piece": {func(w *hostTestWorld, id string) {
			w.stream(id, 1, askTestPiece(0, 3, []byte(`{"a"`)))
			w.stream(id, 2, askTestPiece(2, 3, []byte(`:1}`)))
		}, "invalid_answer"},
		"pieces that aren't JSON": {func(w *hostTestWorld, id string) { w.stream(id, 1, askTestPiece(0, 1, []byte(`{"a"`))) }, "invalid_answer"},
		"a piece that isn't base64": {func(w *hostTestWorld, id string) {
			w.stream(id, 1, map[string]any{"piece": 0, "pieces": 1, "data": "?"})
		}, "invalid_answer"},
		"more than 8 MiB": {func(w *hostTestWorld, id string) { w.stream(id, 1, askTestPiece(0, 2050, make([]byte, 4096))) }, "too_large"},
		"a stream that closes early": {func(w *hostTestWorld, id string) {
			w.stream(id, 1, askTestPiece(0, 2, []byte(`{"a"`)))
			frame, _ := json.Marshal(map[string]any{"type": "host.stream_close", "stream_id": id})
			w.hostServer.HandleClientMessage(w.host, frame)
		}, "invalid_answer"},
		"a computer that goes away": {func(w *hostTestWorld, id string) {
			w.stream(id, 1, askTestPiece(0, 2, []byte(`{"a"`)))
			w.hostServer.Unregister(w.host)
		}, "gone"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newHostTestWorld(t)
			requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
			answered := w.ask(t.Context(), w.askTestClient(), body)
			hostTestFrame(t, w.host)
			c.send(w, w.answerInPieces(requestID))
			if got := w.askCode(t, answered); got != c.want {
				t.Fatalf("refused with %q, want %q", got, c.want)
			}
			w.nothingLeft(t)
		})
	}
}

func TestPiecesStopAtEightMiB(t *testing.T) {
	var reader pieceReader
	encoded, _ := json.Marshal(askTestPiece(0, 3, make([]byte, 16)))
	if _, code := reader.add(encoded); code != "" {
		t.Fatalf("a small piece: %q", code)
	}
	encoded, _ = json.Marshal(askTestPiece(1, 3, make([]byte, hostAskResultLimit)))
	if _, code := reader.add(encoded); code != "too_large" {
		t.Fatalf("a piece past the limit: %q", code)
	}
}

func TestAnHTTPRequestIsCheckedAsOnTheSocket(t *testing.T) {
	w := newHostTestWorld(t)
	_, unknown := w.askTestBody(t, "file.list", `{}`)
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), unknown)); got != "op_not_allowed" {
		t.Fatalf("an unknown op: %q", got)
	}
	_, long := w.askTestBody(t, "workspace.files.change", `{"paths":"`+strings.Repeat("a", hostArgsLimit)+`"}`)
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), long)); got != "invalid" {
		t.Fatalf("args too long: %q", got)
	}
	stranger := w.askTestClient()
	stranger.jkt = newHostTestKey(t).jkt
	_, body := w.askTestBody(t, "workspace.files.list", `{}`)
	if got := w.askCode(t, w.ask(t.Context(), stranger, body)); got != "invalid_proof" {
		t.Fatalf("another key's proof: %q", got)
	}
	host := w.askTestClient()
	host.host = true
	if got := w.askCode(t, w.ask(t.Context(), host, body)); got != "invalid" {
		t.Fatalf("a background program's session: %q", got)
	}
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), []byte(`{"request_id":"short","op":"workspace.files.list"}`))); got != "invalid" {
		t.Fatalf("a bad request id: %q", got)
	}
	if answer := askTestWait(t, w.ask(t.Context(), w.askTestClient(), []byte(`workspaces`))); answer.status != http.StatusBadRequest {
		t.Fatalf("a body that isn't JSON: %d", answer.status)
	}
	w.remoteControl.Store(false)
	_, body = w.askTestBody(t, "workspace.files.list", `{}`)
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)); got != "off" {
		t.Fatalf("remote control is off: %q", got)
	}
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)); got != "invalid_proof" {
		t.Fatalf("a proof sent twice: %q", got)
	}
	w.remoteControl.Store(true)
	hostTestQuiet(t, w.host)
	w.hostServer.Unregister(w.host)
	_, body = w.askTestBody(t, "workspace.files.list", `{}`)
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)); got != "asleep" {
		t.Fatalf("a computer that is asleep: %q", got)
	}
	w.nothingLeft(t)
}

func TestWorkspaceOpsNeedTwoFactorOnTheSocketAndOverHTTP(t *testing.T) {
	for op, want := range map[string]bool{
		"workspace.files.list": true, "workspace.files.change": true, "workspaces.list": true, "app.wait": true,
		"workspace.files.": false, "workspace.files.List": false, "workspace.files.list\n": false, "files.list": false, "folder.write": false,
	} {
		if hostOpAllowed(op) != want || hostOpNeedsTwoFactor(op) != want {
			t.Errorf("%q: allowed %v, needs two-factor %v, want %v", op, hostOpAllowed(op), hostOpNeedsTwoFactor(op), want)
		}
	}
	if hostOpNeedsTwoFactor("status.get") || !hostOpAllowed("status.get") {
		t.Error("status.get changed")
	}

	w := newHostTestWorld(t)
	on, failure := false, error(nil)
	w.phoneServer.hosts.secondFactor = func(context.Context, string) (bool, error) { return on, failure }
	if got := hostTestRefusal(t, w.phone, w.request(t, w.phone, "workspace.files.list", `{}`)); got != "two_factor_required" {
		t.Fatalf("on the socket: %q", got)
	}
	_, body := w.askTestBody(t, "workspace.files.list", `{}`)
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)); got != "two_factor_required" {
		t.Fatalf("over HTTP: %q", got)
	}
	failure = errors.New("no database")
	_, body = w.askTestBody(t, "workspace.files.list", `{}`)
	if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)); got != "internal_error" {
		t.Fatalf("when it can't be checked: %q", got)
	}
	hostTestQuiet(t, w.host)
	on, failure = true, nil
	requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
	answered := w.ask(t.Context(), w.askTestClient(), body)
	if asked := hostTestFrame(t, w.host); asked["two_factor_verified"] != true {
		t.Fatalf("the host was asked %v", asked)
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
	if answer := askTestWait(t, answered); !answer.OK || string(answer.Result) != "null" {
		t.Fatalf("an answer without a result: %+v", answer)
	}
}

func TestAnHTTPRequestIsNoPresenceAndHearsNothingElse(t *testing.T) {
	w := newHostTestWorld(t)
	w.phoneServer.Unregister(w.phone)
	requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
	answered := w.ask(t.Context(), w.askTestClient(), body)
	hostTestFrame(t, w.host)
	w.phoneServer.Mu.RLock()
	var asker *RealtimeClient
	for _, client := range w.phoneServer.connections {
		asker = client
	}
	status, connected, clients := w.phoneServer.connectionStatusLocked("ana"), w.phoneServer.appConnectedLocked("ana"), len(w.phoneServer.clients)
	w.phoneServer.Mu.RUnlock()
	if asker == nil || !asker.asker || status != "offline" || connected || clients != 0 {
		t.Fatalf("asker %+v, status %q, connected %v, %d clients", asker, status, connected, clients)
	}
	w.phoneServer.SendToUsers([]string{"ana"}, []byte(`{"type":"voice"}`))
	w.phoneServer.broadcastReset()
	on := true
	w.phoneServer.deliverPresence(hostRoute{Kind: hostRoutePresence, User: "ana", Device: hostTestLaptop, Online: &on})
	if len(asker.Send) != 0 {
		t.Fatal("the request heard an event")
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
	askTestWait(t, answered)
}

func TestAnHTTPRequestEndsWithItsCallerItsSessionAndItsServer(t *testing.T) {
	t.Run("the caller goes away", func(t *testing.T) {
		w := newHostTestWorld(t)
		ctx, cancel := context.WithCancel(t.Context())
		requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
		answered := w.ask(ctx, w.askTestClient(), body)
		hostTestFrame(t, w.host)
		cancel()
		askTestWait(t, answered)
		w.nothingLeft(t)
		streamID := w.answerInPieces(requestID)
		if closed := hostTestFrame(t, w.host); closed["type"] != "host.stream_close" || closed["stream_id"] != streamID {
			t.Fatalf("the late answer's stream stayed open: %v", closed)
		}
		w.nothingLeft(t)
	})
	t.Run("the caller goes away between pieces", func(t *testing.T) {
		w := newHostTestWorld(t)
		ctx, cancel := context.WithCancel(t.Context())
		requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
		answered := w.ask(ctx, w.askTestClient(), body)
		hostTestFrame(t, w.host)
		streamID := w.answerInPieces(requestID)
		w.stream(streamID, 1, askTestPiece(0, 2, []byte(`{"a"`)))
		cancel()
		askTestWait(t, answered)
		if closed := hostTestFrame(t, w.host); closed["type"] != "host.stream_close" || closed["stream_id"] != streamID {
			t.Fatalf("the host keeps sending: %v", closed)
		}
		w.nothingLeft(t)
	})
	t.Run("the session is signed out", func(t *testing.T) {
		w := newHostTestWorld(t)
		client := w.askTestClient()
		client.SessionID = hostTestID("ses_signed_out")
		_, body := w.askTestBody(t, "workspace.files.list", `{}`)
		answered := w.ask(t.Context(), client, body)
		hostTestFrame(t, w.host)
		w.phoneServer.closeSession(client.SessionID)
		if answer := askTestWait(t, answered); answer.status != http.StatusUnauthorized {
			t.Fatalf("status = %d", answer.status)
		}
		w.nothingLeft(t)
		if !accounts.SessionRevoked(client.SessionID) {
			t.Fatal("the session is not ended")
		}
	})
	t.Run("the server stops", func(t *testing.T) {
		w := newHostTestWorld(t)
		_, body := w.askTestBody(t, "workspace.files.list", `{}`)
		answered := w.ask(t.Context(), w.askTestClient(), body)
		hostTestFrame(t, w.host)
		w.phoneServer.StopWaiting()
		// The computer may do it, so the caller must not hear that it can simply ask again.
		if got := w.askCode(t, answered); got != "timeout" {
			t.Fatalf("a request that was passed on: %q", got)
		}
		_, body = w.askTestBody(t, "workspace.files.change", `{}`)
		if answer := askTestWait(t, w.ask(t.Context(), w.askTestClient(), body)); answer.status != http.StatusServiceUnavailable {
			t.Fatalf("status = %d", answer.status)
		}
		hostTestQuiet(t, w.host)
		w.nothingLeft(t)
	})
	t.Run("nobody answers", func(t *testing.T) {
		previous := hostRequestTTL
		hostRequestTTL = 50 * time.Millisecond
		defer func() { hostRequestTTL = previous }()
		w := newHostTestWorld(t)
		_, body := w.askTestBody(t, "workspace.files.list", `{}`)
		if got := w.askCode(t, w.ask(t.Context(), w.askTestClient(), body)); got != "timeout" {
			t.Fatalf("refused with %q", got)
		}
		w.nothingLeft(t)
	})
}

func TestASpaceChangeLeavesHTTPRequestsAlone(t *testing.T) {
	w := newHostTestWorld(t)
	w.phoneServer.Unregister(w.phone)
	requestID, body := w.askTestBody(t, "workspace.files.list", `{}`)
	answered := w.ask(t.Context(), w.askTestClient(), body)
	hostTestFrame(t, w.host)
	control, _ := json.Marshal(map[string]any{"type": "member.removed", "space_id": "s1", "user_ids": []string{"ana"}})
	w.phoneServer.broadcastControl(control)
	w.answer(map[string]any{"request_id": requestID, "ok": true, "result": 1})
	if answer := askTestWait(t, answered); !answer.OK {
		t.Fatalf("answer = %+v", answer)
	}
	if db.ConnectionInstance(w.host.ConnectionID) == w.phoneServer.instanceID {
		t.Fatal("the test needs two servers")
	}
}
