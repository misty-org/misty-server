package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	. "github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const partHash = "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262"

type filesServer struct {
	*apitest.Server
	http *http.Server
	url  string
}

// startFiles serves the whole router as production does, with a read limit far shorter than the waits in the test.
func startFiles(t *testing.T) *filesServer {
	t.Helper()
	s := apitest.Start(t)
	if err := s.StartRealtime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Realtime.Close() })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := NewHTTPServer(listener.Addr().String(), s.Router)
	server.ReadTimeout = 400 * time.Millisecond
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return &filesServer{Server: s, http: server, url: "http://" + listener.Addr().String()}
}

type partResult struct {
	status int
	header http.Header
	body   []byte
	err    error
}

func (r partResult) want(t *testing.T, status int, code string) partResult {
	t.Helper()
	if r.err != nil || r.status != status || (code != "" && !strings.Contains(string(r.body), `"`+code+`"`)) {
		t.Fatalf("answered %d %.200s %v, want %d %s", r.status, r.body, r.err, status, code)
	}
	return r
}

func (s *filesServer) part(p *apitest.Person, method, id string, part int, data []byte, last bool) func() partResult {
	path := fmt.Sprintf("/v1/me/files/transfers/%s/parts/%d", id, part)
	request, err := http.NewRequest(method, s.url+path, bytes.NewReader(data))
	if err != nil {
		s.T.Fatal(err)
	}
	request.Header.Set("Origin", "tauri://localhost")
	request.Header.Set("X-Misty-CSRF", "1")
	request.Header.Set("DPoP", p.Key.Proof(method, path, ""))
	for _, cookie := range p.Cookies {
		request.AddCookie(cookie)
	}
	if last {
		request.Header.Set("X-Misty-Last", "1")
		request.Header.Set("X-Misty-Hash", partHash)
	}
	done := make(chan partResult, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			done <- partResult{err: err}
			return
		}
		defer response.Body.Close()
		result := partResult{status: response.StatusCode, header: response.Header}
		result.body, result.err = io.ReadAll(response.Body)
		done <- result
	}()
	return func() partResult {
		s.T.Helper()
		select {
		case result := <-done:
			return result
		case <-time.After(20 * time.Second):
			s.T.Fatal("the part got no answer")
			return partResult{}
		}
	}
}

func (s *filesServer) devices(t *testing.T, name string) (laptop, phone, desk *apitest.Person) {
	t.Helper()
	laptop = s.Person(name)
	phone, desk = laptop.SignInAgain("dev_"+uuid.NewString()), laptop.SignInAgain("dev_"+uuid.NewString())
	for _, device := range []*apitest.Person{laptop, phone, desk} {
		if _, err := s.Database.HelloAccountDevice(t.Context(), laptop.ID, "", db.AccountDevice{ID: device.Device, Name: "Device", Platform: "macos"}); err != nil {
			t.Fatal(err)
		}
	}
	return laptop, phone, desk
}

func (s *filesServer) transfer(t *testing.T, by, from, to *apitest.Person) string {
	t.Helper()
	var created struct{ ID string }
	by.Do(http.MethodPost, "/v1/me/files/transfers", map[string]string{"from_device_id": from.Device, "to_device_id": to.Device}).
		Want(http.StatusOK).Decode(&created)
	return created.ID
}

type lockedLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func TestAFileMovesBetweenTwoDevicesThroughTheWholeServer(t *testing.T) {
	s := startFiles(t)
	laptop, phone, desk := s.devices(t, "ana")
	logged := &lockedLog{}
	log.SetOutput(logged)
	defer log.SetOutput(os.Stderr)
	id := s.transfer(t, desk, laptop, phone)

	first, second := make([]byte, 8<<20), []byte("the end of the file")
	_, _ = rand.Read(first)
	// Each side waits longer than the server lets any other request read.
	sent := s.part(laptop, http.MethodPut, id, 0, first, false)
	time.Sleep(time.Second)
	if got := s.part(phone, http.MethodGet, id, 0, nil, false)().want(t, http.StatusOK, ""); !bytes.Equal(got.body, first) {
		t.Fatalf("%d bytes arrived as %d", len(first), len(got.body))
	}
	reading := s.part(phone, http.MethodGet, id, 1, nil, false)
	sent().want(t, http.StatusNoContent, "")
	time.Sleep(time.Second)
	sent = s.part(laptop, http.MethodPut, id, 1, second, true)
	got := reading().want(t, http.StatusOK, "")
	if !bytes.Equal(got.body, second) || got.header.Get("X-Misty-Last") != "1" || got.header.Get("X-Misty-Hash") != partHash ||
		got.header.Get("Content-Length") != fmt.Sprint(len(second)) {
		t.Fatalf("the last part = %q, %v", got.body, got.header)
	}
	phone.Do(http.MethodDelete, "/v1/me/files/transfers/"+id, nil).Want(http.StatusNoContent)
	sent().want(t, http.StatusNoContent, "")
	s.part(phone, http.MethodGet, id, 1, nil, false)().want(t, http.StatusGone, "stopped")

	id = s.transfer(t, desk, laptop, phone)
	s.part(phone, http.MethodPut, id, 0, first, false)().want(t, http.StatusForbidden, "wrong_device")
	s.part(desk, http.MethodPut, id, 0, first, false)().want(t, http.StatusForbidden, "wrong_device")
	s.part(laptop, http.MethodGet, id, 0, nil, false)().want(t, http.StatusForbidden, "wrong_device")
	s.part(laptop, http.MethodPut, id, 0, make([]byte, 8<<20+1), false)().want(t, http.StatusRequestEntityTooLarge, "too_large")
	stranger := s.Person("bo")
	s.part(stranger, http.MethodPut, id, 0, first, false)().want(t, http.StatusNotFound, "unknown_transfer")
	stranger.Do(http.MethodDelete, "/v1/me/files/transfers/"+id, nil).Want(http.StatusNotFound)
	nobody := s.Anonymous()
	s.part(nobody, http.MethodPut, id, 0, first, false)().want(t, http.StatusUnauthorized, "not_authenticated")

	sent, reading = s.part(laptop, http.MethodPut, id, 5, first, false), s.part(phone, http.MethodGet, id, 0, nil, false)
	time.Sleep(300 * time.Millisecond)
	desk.Do(http.MethodDelete, "/v1/me/files/transfers/"+id, nil).Want(http.StatusNoContent)
	sent().want(t, http.StatusGone, "stopped")
	reading().want(t, http.StatusGone, "stopped")

	text := logged.String()
	if !strings.Contains(text, "/v1/me/files/transfers/{transferID}/parts/{part}") {
		t.Fatalf("the requests are not in the log: %.500s", text)
	}
	for _, secret := range []string{id, partHash, "end of the file", laptop.Device} {
		if strings.Contains(text, secret) {
			t.Errorf("the log has %q", secret)
		}
	}
}

func TestATransferIsBetweenTwoOfThePersonsDevices(t *testing.T) {
	s := startFiles(t)
	laptop, phone, _ := s.devices(t, "ana")
	stranger, _, _ := s.devices(t, "bo")
	create := func(by *apitest.Person, from, to string) apitest.Response {
		return by.Do(http.MethodPost, "/v1/me/files/transfers", map[string]string{"from_device_id": from, "to_device_id": to})
	}
	create(laptop, laptop.Device, laptop.Device).Want(http.StatusBadRequest)
	create(laptop, laptop.Device, "phone").Want(http.StatusBadRequest)
	create(laptop, laptop.Device, stranger.Device).Want(http.StatusNotFound)
	create(laptop, laptop.Device, "dev_"+uuid.NewString()).Want(http.StatusNotFound)
	create(s.Anonymous(), laptop.Device, phone.Device).Want(http.StatusUnauthorized)
	create(laptop.SignInAgain(""), laptop.Device, phone.Device).Want(http.StatusForbidden)
	for range 16 {
		s.transfer(t, laptop, laptop, phone)
	}
	if got := create(phone, laptop.Device, phone.Device).Want(http.StatusTooManyRequests).Map(); got["code"] != "too_many_transfers" {
		t.Fatalf("answered %v", got)
	}
}

func TestSigningOutEndsATransferThatIsOpen(t *testing.T) {
	s := startFiles(t)
	laptop, phone, _ := s.devices(t, "ana")
	id := s.transfer(t, laptop, laptop, phone)
	reading := s.part(phone, http.MethodGet, id, 0, nil, false)
	time.Sleep(300 * time.Millisecond)
	laptop.Do(http.MethodPost, "/v1/me/sessions/sign-out-others", nil).Want(http.StatusOK)
	reading().want(t, http.StatusGone, "stopped")
	s.part(phone, http.MethodGet, id, 0, nil, false)().want(t, http.StatusUnauthorized, "not_authenticated")
	s.part(laptop, http.MethodPut, id, 0, []byte("a"), true)().want(t, http.StatusGone, "stopped")
}

func TestTheServerStopsAtOnceWhileDevicesWait(t *testing.T) {
	s := startFiles(t)
	laptop, phone, _ := s.devices(t, "ana")
	id := s.transfer(t, laptop, laptop, phone)
	reading := s.part(phone, http.MethodGet, id, 0, nil, false)
	time.Sleep(300 * time.Millisecond)
	s.Realtime.StopWaiting()
	laptop.Do(http.MethodPost, "/v1/me/files/transfers", map[string]string{"from_device_id": laptop.Device, "to_device_id": phone.Device}).
		Want(http.StatusServiceUnavailable)
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.http.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("stopping took %v", took)
	}
	reading().want(t, http.StatusGone, "stopped")
}

func TestAskingAComputerOverHTTPAnswersInsideTheEnvelope(t *testing.T) {
	s := startFiles(t)
	laptop, phone, _ := s.devices(t, "ana")
	body := map[string]any{"request_id": "req_0123456789abcdef", "op": "files.list", "args": map[string]any{}, "proof": "x"}
	var answer struct {
		OK    *bool
		Error map[string]any
	}
	response := phone.Do(http.MethodPost, "/v1/me/computers/"+laptop.Device+"/requests", body).Want(http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.OK == nil || *answer.OK || answer.Error["code"] != "invalid_proof" {
		t.Fatalf("answered %s", response.Body.String())
	}
	if _, ok := answer.Error["message"].(string); !ok {
		t.Fatalf("the error has no message: %s", response.Body.String())
	}
	phone.Do(http.MethodPost, "/v1/me/computers/"+laptop.Device+"/requests", "files").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/me/computers/"+laptop.Device+"/requests", body).Want(http.StatusUnauthorized)
}
