package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestNoSessionTakesAnotherComputersDevice(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("takeover@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	laptop, phone := testDevice(1), testDevice(2)
	laptopKey := testkit.NewProofKey()

	signed := keyedSession(user.ID, "takeover-laptop", laptopKey)
	signed.DeviceID = laptop.ID
	if err := database.CreateBoundSession(ctx, signed, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateHostSession(ctx, signed.SessionHash, NewSession{SessionHash: security.HashToken("takeover-host"),
		RefreshHash: security.HashToken("takeover-host-refresh"), UserID: user.ID, JKT: testkit.NewProofKey().Thumbprint(),
		Name: "Host", Client: SessionClientHost, Expires: signed.Expires}); err != nil {
		t.Fatal(err)
	}

	thief := keyedSession(user.ID, "takeover-thief", testkit.NewProofKey())
	thief.DeviceID = laptop.ID
	if err := database.CreateBoundSession(ctx, thief, SignInAlerts{}); !errors.Is(err, ErrDeviceMismatch) {
		t.Fatalf("a sign-in with another key claimed the laptop: %v", err)
	}
	if userID, err := database.GetSessionUserID(thief.SessionHash); err != nil || userID != "" {
		t.Fatalf("the refused sign-in left a session: %q, %v", userID, err)
	}

	again := keyedSession(user.ID, "takeover-laptop-again", laptopKey)
	again.DeviceID = laptop.ID
	if err := database.CreateBoundSession(ctx, again, SignInAlerts{}); err != nil {
		t.Fatalf("the laptop signing in again with its own key: %v", err)
	}

	unbound := keyedSession(user.ID, "takeover-unbound", testkit.NewProofKey())
	if err := database.CreateBoundSession(ctx, unbound, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	unboundID := security.SessionPublicIDFromHash(unbound.SessionHash)
	if _, err := database.HelloAccountDevice(ctx, user.ID, unboundID, laptop); !errors.Is(err, ErrDeviceMismatch) {
		t.Fatalf("an unbound session's hello claimed the laptop: %v", err)
	}
	if device, _ := database.SessionDevice(ctx, user.ID, unbound.SessionHash); device != "" {
		t.Fatalf("the refused hello bound the session to %q", device)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, unboundID, phone); err != nil {
		t.Fatalf("an unbound session naming its own device: %v", err)
	}

	hostID := security.SessionPublicIDFromHash(security.HashToken("takeover-host"))
	stored, err := database.HelloAccountDevice(ctx, user.ID, hostID, laptop)
	if err != nil {
		t.Fatalf("the laptop's host saying hello for its own computer: %v", err)
	}
	if stored.ID != laptop.ID {
		t.Fatalf("stored %+v", stored)
	}
	removed, err := database.RemoveAccountDevice(ctx, user.ID, laptop.ID)
	if err != nil {
		t.Fatal(err)
	}
	if removed.SessionID != security.SessionPublicIDFromHash(signed.SessionHash) {
		t.Fatalf("removing the laptop names session %q, not its app's", removed.SessionID)
	}
	TestingClearSessionCache()
	if userID, _ := database.GetSessionUserID(security.HashToken("takeover-host")); userID != "" {
		t.Fatal("the laptop's host outlived its removal")
	}

	for _, hash := range []string{again.SessionHash} {
		if _, err := database.SignOutAccountSession(ctx, user.ID, security.SessionPublicIDFromHash(hash)); err != nil {
			t.Fatal(err)
		}
	}
	replaced := keyedSession(user.ID, "takeover-new-key", testkit.NewProofKey())
	replaced.DeviceID = laptop.ID
	if err := database.CreateBoundSession(ctx, replaced, SignInAlerts{}); err != nil {
		t.Fatalf("a computer whose sessions all ended may sign in with a new key: %v", err)
	}
}

func TestTheFirstComputerToAllowControlBecomesTheMainOne(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("main-computer@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	other, err := database.CreateUser("main-computer-other@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2} {
		if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(n)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := database.SetDeviceRemoteControl(ctx, user.ID, testDevice(1).ID, true)
	if err != nil || !first.RemoteControl || first.Main {
		t.Fatalf("the first computer to allow control should not auto-become main = %+v, %v", first, err)
	}
	first, err = database.SetMainAccountDevice(ctx, user.ID, testDevice(1).ID)
	if err != nil || !first.Main {
		t.Fatalf("explicitly setting main computer = %+v, %v", first, err)
	}
	second, err := database.SetDeviceRemoteControl(ctx, user.ID, testDevice(2).ID, true)
	if err != nil || !second.RemoteControl || second.Main {
		t.Fatalf("a second computer = %+v, %v", second, err)
	}
	off, err := database.SetDeviceRemoteControl(ctx, user.ID, testDevice(1).ID, false)
	if err != nil || off.RemoteControl || !off.Main {
		t.Fatalf("turning control off = %+v, %v", off, err)
	}
	if _, err := database.SetDeviceRemoteControl(ctx, other.ID, testDevice(1).ID, true); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("another account changed this account's computer: %v", err)
	}
	if _, err := database.SetDeviceRemoteControl(ctx, user.ID, testDevice(9).ID, true); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("an unknown computer: %v", err)
	}
	devices, err := database.AccountDevices(ctx, user.ID)
	if err != nil || len(devices) != 2 || !devices[0].Main || devices[1].Main || devices[0].RemoteControl || !devices[1].RemoteControl {
		t.Fatalf("devices = %+v, %v", devices, err)
	}
}

func TestDevicePresenceSaysWhichServerHoldsEachComputer(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("presence-rows@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := database.CreateUser("presence-rows-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	laptop, phone := testDevice(1).ID, testDevice(2).ID

	if first, err := database.EnterDevicePresence(ctx, user.ID, laptop, "live.a", PresenceHost); err != nil || !first {
		t.Fatalf("the laptop's first host connection = %v, %v", first, err)
	}
	if first, err := database.EnterDevicePresence(ctx, user.ID, laptop, "live.b", PresenceHost); err != nil || first {
		t.Fatalf("a second host connection = %v, %v", first, err)
	}
	if _, err := database.EnterDevicePresence(ctx, user.ID, phone, "live.c", PresenceApp); err != nil {
		t.Fatal(err)
	}
	if _, err := database.EnterDevicePresence(ctx, user.ID, "laptop", "live.d", PresenceApp); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a malformed device: %v", err)
	}
	if _, err := database.EnterDevicePresence(ctx, user.ID, phone, "no-instance", PresenceApp); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a connection naming no server: %v", err)
	}

	if target, err := database.HostControlTarget(ctx, user.ID, laptop); err != nil || target.Known {
		t.Fatalf("a computer that never said hello = %+v, %v", target, err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(1)); err != nil {
		t.Fatal(err)
	}
	target, err := database.HostControlTarget(ctx, user.ID, laptop)
	if err != nil || !target.Known || target.RemoteControl || strings.Join(target.Connections, ",") != "live.b,live.a" {
		t.Fatalf("target = %+v, %v", target, err)
	}
	if theirs, err := database.HostControlTarget(ctx, stranger.ID, laptop); err != nil || theirs.Known || len(theirs.Connections) != 0 {
		t.Fatalf("another account reached this computer: %+v, %v", theirs, err)
	}
	online, err := database.DevicesOnline(ctx, user.ID)
	if err != nil || !online[laptop].Host || online[laptop].App || !online[phone].App || online[phone].Host {
		t.Fatalf("online = %+v, %v", online, err)
	}
	if theirs, _ := database.DevicesOnline(ctx, stranger.ID); len(theirs) != 0 {
		t.Fatalf("another account sees %+v", theirs)
	}

	if left, found, err := database.LeaveDevicePresence(ctx, "live.b"); err != nil || !found || left.LastHost || left.DeviceID != laptop {
		t.Fatalf("leaving one of two host connections = %+v, %v, %v", left, found, err)
	}
	if left, found, err := database.LeaveDevicePresence(ctx, "live.a"); err != nil || !found || !left.LastHost {
		t.Fatalf("leaving the last host connection = %+v, %v, %v", left, found, err)
	}
	if _, found, err := database.LeaveDevicePresence(ctx, "live.a"); err != nil || found {
		t.Fatalf("leaving twice = %v, %v", found, err)
	}

	held, err := database.Conn.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := held.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext($1))`, RealtimeInstanceLock("live")); err != nil {
		t.Fatal(err)
	}
	if _, err := database.EnterDevicePresence(ctx, user.ID, laptop, "stopped.x", PresenceHost); err != nil {
		t.Fatal(err)
	}
	cleared, err := database.ClearDeadDevicePresence(ctx, "mine")
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared) != 1 || cleared[0].DeviceID != laptop || !cleared[0].LastHost {
		t.Fatalf("cleared = %+v", cleared)
	}
	if online, _ := database.DevicesOnline(ctx, user.ID); online[laptop].Host || !online[phone].App {
		t.Fatalf("a stopped server's rows stayed or a running one's went: %+v", online)
	}

	if err := database.NotifyHostControl(ctx, []byte(strings.Repeat("a", HostControlLimit+1))); !errors.Is(err, ErrHostControlTooLarge) {
		t.Fatalf("a notification past Postgres's limit: %v", err)
	}
	if err := database.NotifyHostControl(ctx, []byte(`{"k":"presence"}`)); err != nil {
		t.Fatal(err)
	}
}
