package db_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

type pushFixture struct {
	database                 *db.Database
	user                     string
	iphone, android, desktop string
}

func pushSession(t *testing.T, database *db.Database, user, client, platform string) string {
	t.Helper()
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	hash := security.HashToken(sid)
	if err := database.CreateBoundSession(context.Background(), db.NewSession{SessionHash: hash, RefreshHash: security.HashToken(sid + "r"),
		UserID: user, JKT: testkit.NewProofKey().Thumbprint(), Name: platform, Client: client, Platform: platform,
		Expires: time.Now().Add(time.Hour)}, db.SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	return hash
}

func newPushFixture(t *testing.T) pushFixture {
	t.Helper()
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUserWithUsername("phone_owner", "phone@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return pushFixture{
		database: database, user: user.ID,
		iphone:  pushSession(t, database, user.ID, db.SessionClientPhone, "ios"),
		android: pushSession(t, database, user.ID, db.SessionClientPhone, "android"),
		desktop: pushSession(t, database, user.ID, db.SessionClientDesktop, "macos"),
	}
}

var (
	appleToken  = strings.Repeat("a1", 32)
	webEndpoint = "https://ntfy.example.com/upAbcdef"
	webP256DH   = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	webAuth     = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 16))
)

func (f pushFixture) register(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := f.database.SetPushTarget(ctx, f.user, f.iphone, db.PushTarget{Kind: db.PushKindAPNs, Environment: "sandbox", Token: appleToken}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SetPushTarget(ctx, f.user, f.iphone, db.PushTarget{Kind: db.PushKindAPNsStart, Environment: "sandbox", Token: strings.Repeat("b2", 32)}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SetPushTarget(ctx, f.user, f.android, db.PushTarget{Kind: db.PushKindWebPush, Endpoint: webEndpoint, P256DH: webP256DH, Auth: webAuth}); err != nil {
		t.Fatal(err)
	}
}

func (f pushFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.database.SpaceTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(query, args...).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func notice(t *testing.T, code push.Code, thread string) push.Notice {
	t.Helper()
	fields := push.Fields{Agent: "Scout", Title: "Pricing audit"}
	switch code {
	case push.NewSignIn, push.SessionRevoked, push.SecondFactorChanged:
		fields = push.Fields{Who: "Pixel 10"}
	default:
		fields.Space, fields.Channel, fields.Thread = "spc_1", "everyone", thread
	}
	n, err := push.New(code, fields)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOnlyPhoneSessionsHoldPushTargetsForTheirOwnPlatform(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	apns := db.PushTarget{Kind: db.PushKindAPNs, Environment: "production", Token: appleToken}
	if err := f.database.SetPushTarget(ctx, f.user, f.desktop, apns); !errors.Is(err, db.ErrNotPhoneSession) {
		t.Fatalf("a desktop session registered: %v", err)
	}
	if err := f.database.SetPushTarget(ctx, f.user, f.android, apns); !errors.Is(err, db.ErrPushTargetInvalid) {
		t.Fatalf("an Android session registered an APNs token: %v", err)
	}
	if err := f.database.SetPushTarget(ctx, "someone_else", f.iphone, apns); !errors.Is(err, db.ErrSessionNotFound) {
		t.Fatalf("another account used this session: %v", err)
	}
	for name, bad := range map[string]db.PushTarget{
		"activity without a thread": {Kind: db.PushKindAPNsActivity, Environment: "sandbox", Token: appleToken},
		"no environment":            {Kind: db.PushKindAPNs, Token: appleToken},
		"a token that is not hex":   {Kind: db.PushKindAPNs, Environment: "sandbox", Token: strings.Repeat("zz", 32)},
		"a short token":             {Kind: db.PushKindAPNs, Environment: "sandbox", Token: "abcd"},
		"an unknown kind":           {Kind: "fcm", Environment: "sandbox", Token: appleToken},
	} {
		if err := f.database.SetPushTarget(ctx, f.user, f.iphone, bad); !errors.Is(err, db.ErrPushTargetInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.register(t)
	if err := f.database.SetPushTarget(ctx, f.user, f.iphone, apns); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM session_push_targets WHERE session_hash=$1 AND kind='apns' AND environment='production'`, f.iphone); n != 1 {
		t.Fatalf("a new token did not replace the old one: %d", n)
	}
	var sealed []byte
	if err := f.database.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT secret FROM session_push_targets WHERE session_hash=$1 AND kind='webpush'`, f.android).Scan(&sealed)
	}); err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{webEndpoint, webP256DH, webAuth, "ntfy"} {
		if bytes.Contains(sealed, []byte(plain)) {
			t.Fatalf("the Web Push secret is stored in the clear: %s", plain)
		}
	}
	for index := range 40 {
		thread := "thr_" + strings.Repeat("x", 3) + string(rune('a'+index%26)) + string(rune('a'+index/26))
		if err := f.database.SetPushTarget(ctx, f.user, f.iphone, db.PushTarget{Kind: db.PushKindAPNsActivity, Environment: "sandbox",
			Token: appleToken, ThreadID: thread}); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM session_push_targets WHERE session_hash=$1 AND kind='apns_activity'`, f.iphone); n != 32 {
		t.Fatalf("a session keeps %d Live Activity tokens", n)
	}
}

func TestNoticesQueueForEachTargetAndTheLatestStateWins(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	f.register(t)
	running := notice(t, push.TurnRunning, "thr_1")
	if n, err := f.database.EnqueuePush(ctx, f.user, "", running); err != nil || n != 2 {
		t.Fatalf("running queued %d: %v", n, err)
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox o JOIN session_push_targets t ON t.id=o.target_id WHERE t.kind='apns_start'`); n != 1 {
		t.Fatal("a running turn with no Live Activity did not start one")
	}
	if err := f.database.SetPushTarget(ctx, f.user, f.iphone, db.PushTarget{Kind: db.PushKindAPNsActivity, Environment: "sandbox",
		Token: strings.Repeat("c3", 32), ThreadID: "thr_1"}); err != nil {
		t.Fatal(err)
	}
	waiting := notice(t, push.TurnWaiting, "thr_1")
	if n, err := f.database.EnqueuePush(ctx, f.user, "", waiting); err != nil || n != 3 {
		t.Fatalf("waiting queued %d: %v", n, err)
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox WHERE code='turn.running' AND target_id IN (SELECT id FROM session_push_targets WHERE kind='webpush')`); n != 0 {
		t.Fatal("a newer state did not replace the unsent one")
	}
	if n, err := f.database.EnqueuePush(ctx, f.user, "", notice(t, push.TurnRunning, "thr_1")); err != nil || n != 2 {
		t.Fatalf("with a Live Activity, running goes to it and Android only: %d %v", n, err)
	}
	security := notice(t, push.NewSignIn, "")
	if n, err := f.database.EnqueuePush(ctx, f.user, f.iphone, security); err != nil || n != 1 {
		t.Fatalf("a security alert reached the session it is about: %d %v", n, err)
	}
	due, err := f.database.ClaimDuePushes(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]db.DuePush{}
	for _, row := range due {
		kinds[row.Kind+":"+row.Code] = row
		if row.Attempts != 1 {
			t.Fatalf("attempts %d", row.Attempts)
		}
		if _, err := push.ParseNotice(row.Body); err != nil {
			t.Fatalf("stored body %s: %v", row.Body, err)
		}
	}
	if kinds["apns:turn.waiting"].Token != appleToken || kinds["webpush:security.new_sign_in"].Endpoint != webEndpoint ||
		kinds["webpush:security.new_sign_in"].P256DH != webP256DH || kinds["apns_activity:turn.running"].ThreadID != "thr_1" {
		t.Fatalf("claimed %v", kinds)
	}
	if again, _ := f.database.ClaimDuePushes(ctx, 50); len(again) != 0 {
		t.Fatal("a leased push was claimed twice")
	}
	first := due[0]
	if err := f.database.PushRetry(ctx, first.ID, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.database.PushSent(ctx, due[1].ID); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox WHERE id=$1`, due[1].ID); n != 0 {
		t.Fatal("a sent push stayed in the outbox")
	}
	if err := f.database.RemovePushTarget(ctx, first.TargetID); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox WHERE target_id=$1`, first.TargetID); n != 0 {
		t.Fatal("a removed target kept its pushes")
	}
}

func TestAnEndedSessionTakesItsTargetsFilterAndPushesWithIt(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	f.register(t)
	if err := f.database.SetPushFilter(ctx, f.user, f.iphone, db.PushFilter{Spaces: "all", Muted: []string{"spc_1", "spc_1/chn_2", "spc_1"}}); err != nil {
		t.Fatal(err)
	}
	filter, found, err := f.database.SessionPushFilter(ctx, f.iphone)
	if err != nil || !found || filter.Spaces != "all" || len(filter.Muted) != 2 {
		t.Fatalf("filter %+v %v %v", filter, found, err)
	}
	for name, bad := range map[string]db.PushFilter{"unknown level": {Spaces: "some"}, "too many": {Spaces: "all", Muted: make([]string, 501)},
		"blank id": {Spaces: "all", Muted: []string{""}}, "long id": {Spaces: "all", Muted: []string{strings.Repeat("x", 201)}}} {
		if err := f.database.SetPushFilter(ctx, f.user, f.iphone, bad); !errors.Is(err, db.ErrPushTargetInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := f.database.EnqueuePush(ctx, f.user, "", notice(t, push.TurnWaiting, "thr_1")); err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteSession(f.iphone); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM session_push_targets WHERE session_hash=$1`,
		`SELECT count(*) FROM session_push_filters WHERE session_hash=$1`,
	} {
		if n := f.count(t, query, f.iphone); n != 0 {
			t.Fatalf("%s left %d rows", query, n)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox o JOIN session_push_targets t ON t.id=o.target_id WHERE t.session_hash=$1`, f.android); n != 1 {
		t.Fatal("the other phone lost its push")
	}
	if err := f.database.RemovePushTargets(ctx, f.user, f.android); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox`); n != 0 {
		t.Fatal("signing a phone out of push left its pushes")
	}
}

func TestPushesExpireAndSkipChannelsThePersonCannotRead(t *testing.T) {
	f := newPushFixture(t)
	ctx := context.Background()
	f.register(t)
	mention, err := push.New(push.Mention, push.Fields{Space: "spc_1", Channel: "chn_gone", Who: "Ana"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.database.EnqueuePush(ctx, f.user, "", mention); err != nil || n != 2 {
		t.Fatalf("mention queued %d: %v", n, err)
	}
	if _, err := f.database.EnqueuePush(ctx, f.user, "", notice(t, push.QueueReady, "thr_9")); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE push_outbox SET expires_at=now()-interval '1 second' WHERE code='queue.ready'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	due, err := f.database.ClaimDuePushes(ctx, 50)
	if err != nil || len(due) != 0 {
		t.Fatalf("claimed %d pushes the person may not get: %v", len(due), err)
	}
	if n := f.count(t, `SELECT count(*) FROM push_outbox`); n != 0 {
		t.Fatalf("%d unsendable pushes stayed", n)
	}
}

func TestThePushQueueWakesItsWorker(t *testing.T) {
	f := newPushFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.register(t)
	wake, stop, err := f.database.SubscribeWorkerEvents(ctx, "push")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, pending, err := f.database.NextWorkerDelay(ctx, "push"); err != nil || pending {
		t.Fatalf("an empty outbox is pending: %v", err)
	}
	if _, err := f.database.EnqueuePush(ctx, f.user, "", notice(t, push.TurnWaiting, "thr_1")); err != nil {
		t.Fatal(err)
	}
	workerWake(t, wake)
	if delay, pending, err := f.database.NextWorkerDelay(ctx, "push"); err != nil || !pending || delay > 0 {
		t.Fatalf("a new push is not due: %v %v %v", delay, pending, err)
	}
}
