package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestASessionKeepsTheDeviceItSignedInFrom(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("session-device@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	laptop, desk := testDevice(1), testDevice(2)

	signed := keyedSession(user.ID, "session-device-laptop", testkit.NewProofKey())
	signed.DeviceID = laptop.ID
	if err := database.CreateBoundSession(ctx, signed, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	if device, err := database.SessionDevice(ctx, user.ID, signed.SessionHash); err != nil || device != laptop.ID {
		t.Fatalf("the signed-in session's device = %q, %v", device, err)
	}
	signedID := security.SessionPublicIDFromHash(signed.SessionHash)
	if _, err := database.HelloAccountDevice(ctx, user.ID, signedID, desk); !errors.Is(err, ErrDeviceMismatch) {
		t.Fatalf("a session claimed another computer: %v", err)
	}
	if devices, err := database.AccountDevices(ctx, user.ID); err != nil || len(devices) != 0 {
		t.Fatalf("a refused hello recorded a computer: %+v, %v", devices, err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, signedID, laptop); err != nil {
		t.Fatalf("the session's own computer was refused: %v", err)
	}
	if device, _ := database.SessionDevice(ctx, user.ID, signed.SessionHash); device != laptop.ID {
		t.Fatalf("the session's device moved to %q", device)
	}

	if err := database.CreateHostSession(ctx, signed.SessionHash, NewSession{SessionHash: security.HashToken("session-device-host"),
		RefreshHash: security.HashToken("session-device-host-refresh"), UserID: user.ID, JKT: testkit.NewProofKey().Thumbprint(),
		Name: "Host", Client: SessionClientHost, DeviceID: desk.ID, Expires: signed.Expires}); err != nil {
		t.Fatal(err)
	}
	if device, _ := database.SessionDevice(ctx, user.ID, security.HashToken("session-device-host")); device != laptop.ID {
		t.Fatalf("the host's session is on %q, not its app's computer", device)
	}

	unbound := keyedSession(user.ID, "session-device-unbound", testkit.NewProofKey())
	if err := database.CreateBoundSession(ctx, unbound, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	if device, _ := database.SessionDevice(ctx, user.ID, unbound.SessionHash); device != "" {
		t.Fatalf("a session signed in without a device has %q", device)
	}
	unboundID := security.SessionPublicIDFromHash(unbound.SessionHash)
	if _, err := database.HelloAccountDevice(ctx, user.ID, unboundID, desk); err != nil {
		t.Fatal(err)
	}
	if device, _ := database.SessionDevice(ctx, user.ID, unbound.SessionHash); device != desk.ID {
		t.Fatalf("the first hello did not bind the session: %q", device)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, unboundID, testDevice(3)); !errors.Is(err, ErrDeviceMismatch) {
		t.Fatalf("a bound session moved to a third computer: %v", err)
	}

	other, err := database.CreateUser("session-device-other@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if device, _ := database.SessionDevice(ctx, other.ID, signed.SessionHash); device != "" {
		t.Fatalf("another account read this session's device: %q", device)
	}
	if _, err := database.HelloAccountDevice(ctx, other.ID, signedID, laptop); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("another account said hello through this session: %v", err)
	}

	forged := keyedSession(user.ID, "session-device-forged", testkit.NewProofKey())
	forged.DeviceID = "laptop"
	if err := database.CreateBoundSession(ctx, forged, SignInAlerts{}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a malformed device was stored: %v", err)
	}
}
