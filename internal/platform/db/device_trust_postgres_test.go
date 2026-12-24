package db_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func genDeviceKeyPair(t *testing.T) (*ecdsa.PrivateKey, string, json.RawMessage) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jkt := security.Thumbprint(&key.PublicKey)
	jwk, err := json.Marshal(security.PublicJWK(&key.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	return key, jkt, json.RawMessage(jwk)
}

func TestDeviceTrustConfirmationRevocationStopAllAndRecovery(t *testing.T) {
	if os.Getenv("TEST_DB_NAME") == "" {
		t.Skip("requires a test database")
	}
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	user, err := d.CreateUserWithUsername("trust_alice", "trust_alice@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	dev1ID := "dev_00000001-0000-4000-8000-000000000000"
	dev2ID := "dev_00000002-0000-4000-8000-000000000000"
	dev3ID := "dev_00000003-0000-4000-8000-000000000000"

	k1Up, k1UpJKT, k1UpJWK := genDeviceKeyPair(t)
	_, k1BgJKT, k1BgJWK := genDeviceKeyPair(t)
	_, k2UpJKT, k2UpJWK := genDeviceKeyPair(t)
	_, k2BgJKT, k2BgJWK := genDeviceKeyPair(t)
	_, k3UpJKT, k3UpJWK := genDeviceKeyPair(t)

	// First device login is auto-confirmed.
	s1 := testkit.NewDeviceSession(t, d, user.ID, "Laptop 1", dev1ID)
	trust1, err := d.EvaluateLoginDeviceTrust(ctx, user.ID, security.HashToken(s1.SID), db.DeviceKeyPairInput{
		DeviceID: dev1ID, Name: "Laptop 1", Platform: "macos",
		UserPresentJKT: k1UpJKT, UserPresentJWK: k1UpJWK,
		BackgroundJKT: k1BgJKT, BackgroundJWK: k1BgJWK,
	})
	if err != nil || !trust1.Confirmed {
		t.Fatalf("first device trust = (%+v, %v), want confirmed", trust1, err)
	}
	if ok, err := d.SessionDeviceConfirmed(ctx, user.ID, security.HashToken(s1.SID)); err != nil || !ok {
		t.Fatalf("first session confirmed = (%v, %v), want true", ok, err)
	}

	// Remote control must NOT auto-promote to main computer.
	rcDev, err := d.SetDeviceRemoteControl(ctx, user.ID, dev1ID, true)
	if err != nil || !rcDev.RemoteControl || rcDev.Main {
		t.Fatalf("SetDeviceRemoteControl = (%+v, %v), want remote_control=true main=false", rcDev, err)
	}

	// Update device capabilities.
	updatedCaps, err := d.UpdateAccountDeviceCapabilities(ctx, user.ID, dev1ID, db.DeviceCapabilities{
		CLIs:               []db.DeviceCLICapability{{ID: "claude", Installed: true, SignedIn: true}},
		WorkspaceIDs:       []string{"ws_1"},
		BrowserAvailable:   true,
		CommandLockSupport: true,
		BiometricStepUp:    true,
		MistyVersion:       "1.0.0",
		SupportedOps:       []string{"bot.job"},
	})
	if err != nil || len(updatedCaps.Capabilities) == 0 {
		t.Fatalf("UpdateAccountDeviceCapabilities = (%+v, %v)", updatedCaps, err)
	}

	// Second device login creates unconfirmed session + pending confirmation.
	s2 := testkit.NewDeviceSession(t, d, user.ID, "Laptop 2", dev2ID)
	trust2, err := d.EvaluateLoginDeviceTrust(ctx, user.ID, security.HashToken(s2.SID), db.DeviceKeyPairInput{
		DeviceID: dev2ID, Name: "Laptop 2", Platform: "linux",
		UserPresentJKT: k2UpJKT, UserPresentJWK: k2UpJWK,
		BackgroundJKT: k2BgJKT, BackgroundJWK: k2BgJWK,
	})
	if err != nil || trust2.Confirmed || trust2.Confirmation == nil || trust2.ShortCode == "" {
		t.Fatalf("second device trust = (%+v, %v)", trust2, err)
	}
	if ok, err := d.SessionDeviceConfirmed(ctx, user.ID, security.HashToken(s2.SID)); err != nil || ok {
		t.Fatalf("second session confirmed before approval = (%v, %v), want false", ok, err)
	}

	// Wrong short code increments attempts and rejects.
	confirmPayload := db.DeviceConfirmSignPayload(trust2.Confirmation.ID, dev2ID, k2UpJKT, k2BgJKT)
	confirmSig, err := security.SignRecord(k1Up, security.DomainDeviceConfirm, confirmPayload, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.ConfirmDevice(ctx, user.ID, dev1ID, trust2.Confirmation.ID, "WRONG-CODE", confirmSig); !errors.Is(err, db.ErrConfirmationInvalidCode) {
		t.Fatalf("wrong short code err = %v, want ErrConfirmationInvalidCode", err)
	}

	// Valid short code + ES256 signed note confirms device 2 with both named keys.
	confirmed, dev2, err := d.ConfirmDevice(ctx, user.ID, dev1ID, trust2.Confirmation.ID, trust2.ShortCode, confirmSig)
	if err != nil || confirmed.State != "confirmed" || dev2.UserPresentJKT != k2UpJKT || dev2.BackgroundJKT != k2BgJKT {
		t.Fatalf("ConfirmDevice = (%+v, %+v, %v)", confirmed, dev2, err)
	}
	if ok, err := d.SessionDeviceConfirmed(ctx, user.ID, security.HashToken(s2.SID)); err != nil || !ok {
		t.Fatalf("second session confirmed after approval = (%v, %v), want true", ok, err)
	}

	// Seed a Bot signed by dev2 and a waiting queue entry targeted at dev2.
	if _, err := d.Conn.ExecContext(ctx, `
		INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,signed_by_device_id)
		VALUES('bot_signed_by_dev2','srv_test',$1,'Helper','thr_1',$2)
	`, user.ID, dev2ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Conn.ExecContext(ctx, `
		INSERT INTO owner_queued_messages(id,owner_user_id,session_id,target_device_id,from_device_id,from_jkt,op,args,proof,state)
		VALUES('qmsg_0000000000000001',$1,'sess_1',$2,$3,$4,'bot.message','{}','proof','waiting')
	`, user.ID, dev2ID, dev1ID, k1UpJKT); err != nil {
		t.Fatal(err)
	}

	// RemoveDevice revokes dev2, refuses waiting queue entries, and returns affected bots.
	revokeSig, err := security.SignRecord(k1Up, security.DomainDeviceRevoke, db.DeviceRevokeSignPayload(dev2ID), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	removed, err := d.RemoveDevice(ctx, user.ID, dev1ID, dev2ID, revokeSig)
	if err != nil || removed.RefusedQueueCnt != 1 || len(removed.AffectedBotIDs) != 1 || removed.AffectedBotIDs[0] != "bot_signed_by_dev2" {
		t.Fatalf("RemoveDevice = (%+v, %v)", removed, err)
	}
	var qState, qRefusal string
	if err := d.Conn.QueryRowContext(ctx, `SELECT state, refusal FROM owner_queued_messages WHERE id='qmsg_0000000000000001'`).Scan(&qState, &qRefusal); err != nil {
		t.Fatal(err)
	}
	if qState != "refused" || qRefusal != "Choose a device" {
		t.Fatalf("queue after device removal = (%q, %q), want (refused, Choose a device)", qState, qRefusal)
	}
	revs, err := d.ListDeviceRevocations(ctx, user.ID)
	if err != nil || len(revs) != 1 || revs[0].DeviceID != dev2ID {
		t.Fatalf("ListDeviceRevocations = (%+v, %v)", revs, err)
	}

	// StopAllBots increments epoch and updates controls.
	ctrl, err := d.StopAllBots(ctx, user.ID)
	if err != nil || ctrl.StopAllBotsEpoch != 1 || ctrl.StopAllBotsAt == nil {
		t.Fatalf("StopAllBots = (%+v, %v)", ctrl, err)
	}

	// Lost-last-device 24h recovery using backup code.
	rawBackup := "ABCD-EFGH-IJKL-MNOP"
	if err := d.ReplaceBackupCodes(ctx, user.ID, []string{db.HashBackupCode(rawBackup)}); err != nil {
		t.Fatal(err)
	}
	recReq, err := d.StartLastDeviceRecovery(ctx, user.ID, rawBackup, db.DeviceKeyPairInput{
		DeviceID: dev3ID, Name: "Recovery Mac", Platform: "macos",
		UserPresentJKT: k3UpJKT, UserPresentJWK: k3UpJWK,
	})
	if err != nil || recReq.State != "waiting" {
		t.Fatalf("StartLastDeviceRecovery = (%+v, %v)", recReq, err)
	}
	if _, _, err := d.CompleteLastDeviceRecovery(ctx, user.ID, recReq.ID); !errors.Is(err, db.ErrRecoveryNotReady) {
		t.Fatalf("early CompleteLastDeviceRecovery = %v, want ErrRecoveryNotReady", err)
	}
	if _, err := d.Conn.ExecContext(ctx, `UPDATE account_recovery_requests SET ready_at=now()-interval '1 minute' WHERE id=$1`, recReq.ID); err != nil {
		t.Fatal(err)
	}
	doneReq, dev3, err := d.CompleteLastDeviceRecovery(ctx, user.ID, recReq.ID)
	if err != nil || doneReq.State != "completed" || dev3.ID != dev3ID || dev3.ConfirmedAt == nil {
		t.Fatalf("CompleteLastDeviceRecovery = (%+v, %+v, %v)", doneReq, dev3, err)
	}
	var botReconfirm bool
	var botDisabled *time.Time
	if err := d.Conn.QueryRowContext(ctx, `SELECT requires_reconfirm, disabled_at FROM owner_bots WHERE id='bot_signed_by_dev2'`).Scan(&botReconfirm, &botDisabled); err != nil {
		t.Fatal(err)
	}
	if !botReconfirm || botDisabled == nil {
		t.Fatalf("bot after recovery = (requires_reconfirm=%v, disabled_at=%v), want true + disabled", botReconfirm, botDisabled)
	}
	ctrlAfter, err := d.GetAccountBotControls(ctx, user.ID)
	if err != nil || !ctrlAfter.BotsRequireReconfirm {
		t.Fatalf("controls after recovery = (%+v, %v)", ctrlAfter, err)
	}
}
