package load

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

// TestCopies measures running copies of the server from outside, one message at a time: how long the sender waits, and how
// long until everyone in the channel has it. MISTY_LOAD_URLS names the copies that answer requests, with commas between.
func TestCopies(t *testing.T) {
	copies := strings.FieldsFunc(os.Getenv("MISTY_LOAD_URLS"), func(r rune) bool { return r == ',' })
	if len(copies) == 0 {
		t.Skip("set MISTY_LOAD_URLS to measure running copies of the server")
	}
	const people, messages = 15, 300
	testkit.ApplyDatabaseEnvironment(t)
	server, err := app.CreateServerWithStore(apitest.NewBlobStore("https://api.misty.test/v1"))
	must(t, err)
	must(t, server.Database.Start())
	defer server.Database.Stop()
	database, ctx := server.Database, t.Context()

	// Everyone has an address of their own, because the limits count by address.
	address := map[string]string{}
	send := func(who testkit.BoundSession, copy int, method, path string, body, into any) {
		t.Helper()
		raw, err := json.Marshal(body)
		must(t, err)
		request, err := http.NewRequestWithContext(ctx, method, copies[copy%len(copies)]+path, bytes.NewReader(raw))
		must(t, err)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "tauri://localhost")
		request.Header.Set("X-Misty-CSRF", "1")
		request.Header.Set("X-Forwarded-For", address[who.UserID])
		request.Header.Set("Authorization", "DPoP "+who.Access)
		request.Header.Set("DPoP", who.Key.Proof(method, path, who.Access))
		response, err := http.DefaultClient.Do(request)
		must(t, err)
		defer response.Body.Close()
		said, err := io.ReadAll(response.Body)
		must(t, err)
		if response.StatusCode >= 300 {
			t.Fatalf("%s %s = %d %s", method, path, response.StatusCode, said)
		}
		if into != nil {
			must(t, json.Unmarshal(said, into))
		}
	}
	run := time.Now().UnixNano()
	var all []testkit.BoundSession
	var space, channel, owner string
	for p := range people {
		user, err := database.CreateUserWithUsername(fmt.Sprintf("c%d_%d", run%1e9, p), fmt.Sprintf("copies_%d_%d@load.test", run, p), "correct horse battery staple")
		must(t, err)
		address[user.ID] = fmt.Sprintf("198.18.%d.%d", run/1e9%250, p+1)
		all = append(all, testkit.NewDeviceSession(t, database, user.ID, "Mac", ""))
		if p == 0 {
			owner = user.ID
			made, err := database.TestingCreateSpace(ctx, user.ID, "Copies")
			must(t, err)
			space = made.ID
			room, err := database.CreateSpaceConversation(ctx, user.ID, space, "live", nil)
			must(t, err)
			channel = room.ID
			continue
		}
		invite, err := database.TestingInviteToSpace(ctx, owner, space, user.Email)
		must(t, err)
		_, err = database.RespondToSpaceInvite(ctx, user.ID, invite.ID, true)
		must(t, err)
	}

	arrived := make(chan time.Time, people*messages)
	for p, who := range all {
		var ticket struct{ Ticket string }
		send(who, p, http.MethodPost, "/v1/realtime/tickets", map[string]any{}, &ticket)
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(copies[p%len(copies)], "http")+"/v1/realtime?ticket="+ticket.Ticket, nil)
		must(t, err)
		defer conn.Close()
		go func() {
			for {
				_, raw, err := conn.ReadMessage()
				if err != nil {
					return
				}
				if strings.Contains(string(raw), "live message ") {
					arrived <- time.Now()
				}
			}
		}()
	}
	time.Sleep(500 * time.Millisecond)

	var answered, delivered []time.Duration
	for m := range messages {
		began := time.Now()
		send(all[m%people], m, http.MethodPost, "/v1/spaces/"+space+"/conversations/"+channel+"/messages", map[string]any{
			"client_nonce": fmt.Sprintf("copies-%d-%d", run, m), "content": []map[string]any{{"type": "text", "text": fmt.Sprintf("live message %d", m)}}}, nil)
		answered = append(answered, time.Since(began))
		for got := range people {
			select {
			case at := <-arrived:
				delivered = append(delivered, at.Sub(began))
			case <-time.After(5 * time.Second):
				t.Fatalf("message %d reached %d of %d people", m, got, people)
			}
		}
	}
	for name, times := range map[string][]time.Duration{"the sender waits": answered, "everyone has it": delivered} {
		slices.Sort(times)
		t.Logf("%-17s half %6.1f ms  95%% %6.1f ms", name, float64(times[len(times)/2].Microseconds())/1000, float64(times[len(times)*95/100].Microseconds())/1000)
	}
}
