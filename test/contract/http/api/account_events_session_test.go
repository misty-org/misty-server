package api

import (
	"bufio"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestAccountEventsRevalidateSessionWithoutReconnecting(t *testing.T) {
	database := openPresenceTestDatabase(t)
	restore := TestingSetAccountEventSessionCheck(100 * time.Millisecond)
	defer restore()
	user, err := database.CreateUser("account-stream-session@example.invalid", "password123")
	if err != nil {
		t.Fatal(err)
	}
	session := testkit.NewBoundSession(t, database, user.ID, "stream")
	sid := session.SID
	service, err := NewSpacesService(database, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(accounts.SessionMiddleware(service.AccountEvents()))
	defer server.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: session.Access})
	req.Header.Set("DPoP", session.Key.ProofFor(http.MethodGet, server.URL, ""))
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatal("open stream", res, err)
	}
	defer res.Body.Close()
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(res.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	select {
	case line := <-lines:
		if !strings.Contains(line, `"reset"`) {
			t.Fatal("stream did not start with reset", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no initial reset")
	}
	deadline := time.After(500 * time.Millisecond)
wait:
	for {
		select {
		case line, open := <-lines:
			if !open {
				t.Fatal("active session's stream ended")
			}
			if strings.Contains(line, "reset") {
				t.Fatal("active session's stream reset", line)
			}
		case <-deadline:
			break wait
		}
	}
	if err := database.DeleteSession(security.HashToken(sid)); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-lines:
			if !open {
				return
			}
		case <-timeout:
			t.Fatal("revoked session's stream stayed open")
		}
	}
}
