package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

type queueWorld struct {
	database    *db.Database
	router      http.Handler
	phone, host testkit.BoundSession
	userID      string
}

func newQueueWorld(t *testing.T, name string) queueWorld {
	t.Helper()
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUserWithUsername(name, name+"@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	mintBoundSession(t, database, user.ID)
	laptop := testkit.NewDeviceSession(t, database, user.ID, "Laptop", hostTestLaptop)
	phone := testkit.NewDeviceSession(t, database, user.ID, "Phone", hostTestPhone)
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	host := testkit.BoundSession{UserID: user.ID, SID: sid, Key: testkit.NewProofKey()}
	if err := database.CreateHostSession(t.Context(), security.HashToken(laptop.SID), db.NewSession{
		SessionHash: security.HashToken(sid), RefreshHash: security.HashToken(sid + "r"), UserID: user.ID,
		JKT: host.Key.Thumbprint(), Name: "Host", Client: db.SessionClientHost, Expires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if host.Access, err = signer.Mint(user.ID, sid, "access", host.Key.Thumbprint(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.HelloAccountDevice(t.Context(), user.ID, laptop.PublicID(), db.AccountDevice{
		ID: hostTestLaptop, Name: "Laptop", Platform: "macos",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertOwnerAgentSession(t.Context(), user.ID, db.PutOwnerAgentSessionInput{
		ID: "sess_1", WorkspaceID: "w1", DeviceID: hostTestLaptop, EngineID: "claude", Title: "Fix the tests",
	}); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Use(accounts.SessionMiddleware)
	router.Get("/v1/me/queued-messages", ListQueuedMessages(database))
	router.Post("/v1/me/queued-messages", SendQueuedMessage(database, NewRealtimeService(nil, "")))
	router.Put("/v1/me/queued-messages/order", OrderQueuedMessages(database))
	router.Delete("/v1/me/queued-messages/{messageID}", CancelQueuedMessage(database))
	router.Post("/v1/me/queued-messages/{messageID}/take", TakeQueuedMessage(database))
	router.Post("/v1/me/queued-messages/{messageID}/finish", FinishQueuedMessage(database))
	router.Get("/v1/me/queued-attachments/{attachmentID}", GetQueuedAttachment(database))
	router.Put("/v1/me/queued-attachments/{attachmentID}", PutQueuedAttachment(database))
	return queueWorld{database: database, router: router, phone: phone, host: host, userID: user.ID}
}

func (w queueWorld) do(t *testing.T, from testkit.BoundSession, method, path string, body any, want int) []byte {
	t.Helper()
	rec := doOwnerJSON(t, w.router, from, "", method, "/v1/me/"+path, body)
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d (%s)", method, path, rec.Code, want, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func (w queueWorld) message(id, op, args string, attachments ...string) map[string]any {
	return map[string]any{"id": id, "target_device_id": hostTestLaptop, "op": op, "args": args, "attachments": attachments,
		"proof": w.phone.Key.HostProof(security.HostRequest{RequestID: id, Target: hostTestLaptop, Op: op, Args: []byte(args)})}
}

func (w queueWorld) waiting(t *testing.T, query string) []db.QueuedMessage {
	t.Helper()
	var list struct{ Messages []db.QueuedMessage }
	if err := json.Unmarshal(w.do(t, w.phone, http.MethodGet, "queued-messages"+query, nil, http.StatusOK), &list); err != nil {
		t.Fatal(err)
	}
	return list.Messages
}

func (w queueWorld) turnOnTwoFactor(t *testing.T) {
	t.Helper()
	if err := w.database.StartSecondFactor(t.Context(), w.userID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if err := w.database.UseSecondFactorStep(t.Context(), w.userID, 1, true, nil); err != nil {
		t.Fatal(err)
	}
}

// bot makes a Bot that lives on the laptop.
func (w queueWorld) bot(t *testing.T, id string) {
	t.Helper()
	if err := w.database.WithRLSContext(t.Context(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,default_device_id) VALUES($1,'srv_test',$2,'Harbor',$1,$3)`,
			id, w.userID, hostTestLaptop)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// laptopConnects shows the laptop as online through another copy of the server.
func (w queueWorld) laptopConnects(t *testing.T) {
	t.Helper()
	if _, err := w.database.EnterDevicePresence(t.Context(), w.userID, hostTestLaptop, "elsewhere."+w.userID, db.PresenceHost); err != nil {
		t.Fatal(err)
	}
}

const queuedArgs = `{"session":"sess_1","text":"Run \"the\" tests"}`

func TestQueuedMessageIsRefusedUnlessTheDeviceMaySendIt(t *testing.T) {
	w := newQueueWorld(t, "queue_refusals")
	id := hostTestID("req")
	send := w.message(id, db.OpConversationMessage, queuedArgs)
	w.do(t, w.phone, http.MethodPost, "queued-messages", send, http.StatusForbidden)
	w.turnOnTwoFactor(t)
	w.do(t, w.phone, http.MethodPost, "queued-messages", send, http.StatusConflict)
	if _, err := w.database.SetDeviceRemoteControl(t.Context(), w.userID, hostTestLaptop, true); err != nil {
		t.Fatal(err)
	}

	changed := w.message(id, db.OpConversationMessage, queuedArgs)
	changed["args"] = `{"session":"sess_1","text":"Delete everything"}`
	w.do(t, w.phone, http.MethodPost, "queued-messages", changed, http.StatusForbidden)
	w.do(t, w.host, http.MethodPost, "queued-messages", send, http.StatusForbidden)
	for name, bad := range map[string]map[string]any{
		"another request": w.message(id, "terminal.open", queuedArgs),
		"no conversation": w.message(id, db.OpConversationMessage, `{"text":"hi"}`),
		"a missing file":  w.message(id, db.OpConversationMessage, queuedArgs, hostTestID("att")),
	} {
		if rec := doOwnerJSON(t, w.router, w.phone, "", http.MethodPost, "/v1/me/queued-messages", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d (%s)", name, rec.Code, rec.Body.String())
		}
	}
	w.do(t, w.phone, http.MethodPost, "queued-messages",
		w.message(id, db.OpConversationMessage, `{"session":"unknown","text":"hi"}`), http.StatusNotFound)
	if left := w.waiting(t, ""); len(left) != 0 {
		t.Fatalf("refused messages are waiting: %+v", left)
	}

	w.do(t, w.phone, http.MethodPost, "queued-messages", send, http.StatusAccepted)
	w.bot(t, "bot_new")
	toBot := w.message(hostTestID("req"), db.OpBotMessage, `{"session":"bot_new","bot_id":"bot_new","text":"hi"}`)
	w.do(t, w.phone, http.MethodPost, "queued-messages", w.message(hostTestID("req"), db.OpBotMessage, `{"session":"bot_new","text":"hi"}`), http.StatusBadRequest)
	if refused := w.do(t, w.phone, http.MethodPost, "queued-messages", toBot, http.StatusConflict); !bytes.Contains(refused, []byte("computer_offline")) {
		t.Fatalf("a Bot whose computer is off = %s", refused)
	}
	w.laptopConnects(t)
	w.do(t, w.phone, http.MethodPost, "queued-messages", toBot, http.StatusAccepted)
}

func TestQueuedMessageWaitsForItsComputer(t *testing.T) {
	w := newQueueWorld(t, "queue_waits")
	w.turnOnTwoFactor(t)
	if _, err := w.database.SetDeviceRemoteControl(t.Context(), w.userID, hostTestLaptop, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, unsubscribe, err := w.database.SubscribeAccountEvents(ctx, w.userID)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	photo := bytes.Repeat([]byte{0xff, 0x00, 0x10}, 5000)
	attachment := hostTestID("att")
	put := httptest.NewRequest(http.MethodPut, "http://example.test/v1/me/queued-attachments/"+attachment, bytes.NewReader(photo))
	put.Header.Set("Authorization", "DPoP "+w.phone.Access)
	put.Header.Set("DPoP", w.phone.Key.ProofFor(http.MethodPut, put.URL.String(), w.phone.Access))
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, put)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT attachment = %d (%s)", rec.Code, rec.Body.String())
	}

	first, second, third := hostTestID("req"), hostTestID("req"), hostTestID("req")
	sent := w.message(first, db.OpConversationMessage, queuedArgs, attachment)
	// Taking a message back to change it leaves its file for the next one.
	draft := hostTestID("req")
	w.do(t, w.phone, http.MethodPost, "queued-messages", w.message(draft, db.OpConversationMessage, queuedArgs, attachment), http.StatusAccepted)
	w.do(t, w.phone, http.MethodDelete, "queued-messages/"+draft, nil, http.StatusNoContent)
	w.do(t, w.phone, http.MethodPost, "queued-messages", sent, http.StatusAccepted)
	w.do(t, w.phone, http.MethodPost, "queued-messages", sent, http.StatusAccepted)
	for _, id := range []string{second, third} {
		w.do(t, w.phone, http.MethodPost, "queued-messages", w.message(id, db.OpConversationMessage, queuedArgs), http.StatusAccepted)
	}
	deadline := time.After(10 * time.Second)
	for heard := false; !heard; {
		select {
		case event := <-events:
			heard = event.Topic == db.AccountTopicQueue && event.ID == "sess_1"
		case <-deadline:
			t.Fatal("the owner's other devices were not told")
		}
	}
	list := w.waiting(t, "?session_id=sess_1")
	if len(list) != 3 || list[0].ID != first || list[0].Args != queuedArgs || list[0].FromJKT != w.phone.Key.Thumbprint() {
		t.Fatalf("waiting = %+v", list)
	}
	if others := w.waiting(t, "?device_id="+hostTestDesk); len(others) != 0 {
		t.Fatalf("another computer sees %+v", others)
	}

	w.do(t, w.phone, http.MethodPut, "queued-messages/order", map[string]any{"session_id": "sess_1", "ids": []string{third, first}}, http.StatusNoContent)
	if list = w.waiting(t, ""); list[0].ID != third || list[1].ID != second || list[2].ID != first {
		t.Fatalf("order = %s %s %s", list[0].ID, list[1].ID, list[2].ID)
	}

	w.do(t, w.phone, http.MethodPost, "queued-messages/"+first+"/take", nil, http.StatusForbidden)
	if got := w.do(t, w.host, http.MethodGet, "queued-attachments/"+attachment, nil, http.StatusOK); !bytes.Equal(got, photo) {
		t.Fatalf("the attachment came back with %d bytes", len(got))
	}
	if answer := w.do(t, w.host, http.MethodPost, "queued-messages/"+first+"/take", nil, http.StatusOK); !bytes.Contains(answer, []byte(`"two_factor_verified":true`)) {
		t.Fatalf("take = %s", answer)
	}
	w.do(t, w.phone, http.MethodDelete, "queued-messages/"+first, nil, http.StatusConflict)
	w.do(t, w.host, http.MethodPost, "queued-messages/"+first+"/finish", map[string]any{}, http.StatusNoContent)
	w.do(t, w.host, http.MethodGet, "queued-attachments/"+attachment, nil, http.StatusNotFound)

	w.do(t, w.host, http.MethodPost, "queued-messages/"+second+"/take", nil, http.StatusOK)
	w.do(t, w.host, http.MethodPost, "queued-messages/"+second+"/finish", map[string]any{"refusal": "That folder is gone."}, http.StatusNoContent)
	if list = w.waiting(t, ""); len(list) != 2 || list[1].State != "refused" || list[1].Refusal != "That folder is gone." {
		t.Fatalf("after a refusal = %+v", list)
	}
	w.do(t, w.phone, http.MethodDelete, "queued-messages/"+second, nil, http.StatusNoContent)

	// A phone that signs out takes its waiting messages with it.
	if err := w.database.DeleteSession(security.HashToken(w.phone.SID)); err != nil {
		t.Fatal(err)
	}
	w.do(t, w.host, http.MethodPost, "queued-messages/"+third+"/take", nil, http.StatusNotFound)
	var left struct{ Messages []db.QueuedMessage }
	if err := json.Unmarshal(w.do(t, w.host, http.MethodGet, "queued-messages", nil, http.StatusOK), &left); err != nil || len(left.Messages) != 0 {
		t.Fatalf("messages of a signed-out phone = %+v, %v", left, err)
	}
}

func TestQueuedMessagesGoWithTheirConversationAndTheirComputer(t *testing.T) {
	w := newQueueWorld(t, "queue_removed")
	w.turnOnTwoFactor(t)
	if _, err := w.database.SetDeviceRemoteControl(t.Context(), w.userID, hostTestLaptop, true); err != nil {
		t.Fatal(err)
	}
	send := func(op, args string) {
		t.Helper()
		w.do(t, w.phone, http.MethodPost, "queued-messages", w.message(hostTestID("req"), op, args), http.StatusAccepted)
	}
	send(db.OpConversationMessage, queuedArgs)
	w.bot(t, "bot_1")
	w.laptopConnects(t)
	send(db.OpBotMessage, `{"session":"bot_1","bot_id":"bot_1","text":"hi"}`)
	if err := w.database.DeleteOwnerAgentSession(t.Context(), w.userID, "sess_1"); err != nil {
		t.Fatal(err)
	}
	if left := w.waiting(t, ""); len(left) != 1 || left[0].SessionID != "bot_1" {
		t.Fatalf("after its conversation was deleted = %+v", left)
	}
	if err := w.database.WithRLSContext(t.Context(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM account_devices WHERE user_id=$1 AND device_id=$2`, w.userID, hostTestLaptop)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if left := w.waiting(t, ""); len(left) != 0 {
		t.Fatalf("after its computer was removed = %+v", left)
	}
}
