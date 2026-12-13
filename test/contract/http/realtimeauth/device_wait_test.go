package realtimeauth

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
	"time"
)

type waited struct {
	event string
	err   error
}

func (l *live) streamDevice(t *testing.T, request deviceRequest) (<-chan struct{}, <-chan waited) {
	t.Helper()
	opened := make(chan struct{})
	result := make(chan waited, 1)
	address := l.http.URL + "/v1/auth/device/" + request.ID
	wait, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	wait.Header.Set("DPoP", request.device.Key.ProofFor(http.MethodGet, address, ""))
	go func() {
		client := &http.Client{Timeout: 30 * time.Second}
		response, err := client.Do(wait)
		if err != nil {
			close(opened)
			result <- waited{err: err}
			return
		}
		defer response.Body.Close()
		close(opened)
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			if event, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
				result <- waited{event: event}
				return
			}
		}
		result <- waited{err: scanner.Err()}
	}()
	return opened, result
}

func await(t *testing.T, result <-chan waited) string {
	t.Helper()
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.event
	case <-time.After(20 * time.Second):
		t.Fatal("the device wait never ended")
		return ""
	}
}

func TestAWaitingDeviceHearsTheApprovalAsItHappens(t *testing.T) {
	l := startLive(t)
	ana := l.Person("ana")
	request := startDeviceSignIn(t, l.Server, "Streaming laptop")
	opened, result := l.streamDevice(t, request)
	<-opened
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNoContent)
	if event := await(t, result); event != "approved" {
		t.Fatalf("event %q", event)
	}
}

func TestAWaitingDeviceHearsWhenItsCodeRunsOut(t *testing.T) {
	l := startLive(t)
	request := startDeviceSignIn(t, l.Server, "Expiring laptop")
	service(t, l.Server, `UPDATE device_sign_in_requests SET expires_at=now()+interval '1 second' WHERE name='Expiring laptop'`)
	_, result := l.streamDevice(t, request)
	if event := await(t, result); event != "expired" {
		t.Fatalf("event %q", event)
	}
}
