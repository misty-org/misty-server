package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func testDevice(n int) AccountDevice {
	return AccountDevice{
		ID:         fmt.Sprintf("dev_%08x-0000-4000-8000-000000000000", n),
		Name:       fmt.Sprintf("Computer %d", n),
		Platform:   "macos",
		EndpointID: strings.Repeat(fmt.Sprintf("%02x", n), 32),
	}
}

func TestAccountDevicesRegisterOnHelloAndKeepOneRowPerComputer(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("devices-hello@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	first, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(1))
	if err != nil {
		t.Fatalf("HelloAccountDevice() error = %v", err)
	}
	if first.ID != testDevice(1).ID || first.EndpointID != testDevice(1).EndpointID || first.Platform != "macos" {
		t.Fatalf("stored device = %#v", first)
	}

	renamed := testDevice(1)
	renamed.Name, renamed.Platform = "Studio", "linux"
	again, err := database.HelloAccountDevice(ctx, user.ID, "", renamed)
	if err != nil {
		t.Fatalf("second HelloAccountDevice() error = %v", err)
	}
	if again.Name != "Studio" || again.Platform != "linux" || !again.CreatedAt.Equal(first.CreatedAt) || again.LastSeenAt.Before(first.LastSeenAt) {
		t.Fatalf("a second hello did not update the same row: %#v then %#v", first, again)
	}

	moved := testDevice(2)
	moved.EndpointID = testDevice(1).EndpointID
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", moved); err != nil {
		t.Fatalf("hello with the same endpoint under a new id: %v", err)
	}
	devices, err := database.AccountDevices(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].ID != moved.ID {
		t.Fatalf("one endpoint must stay one computer, got %#v", devices)
	}

	other, err := database.CreateUser("devices-other@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.HelloAccountDevice(ctx, other.ID, "", moved); err != nil {
		t.Fatalf("another account may say hello from the same computer: %v", err)
	}
	if devices, _ := database.AccountDevices(ctx, user.ID); len(devices) != 1 {
		t.Fatalf("another account's hello changed this account's devices: %#v", devices)
	}
	if devices, _ := database.AccountDevices(ctx, other.ID); len(devices) != 1 {
		t.Fatalf("other account devices = %#v", devices)
	}
}

func TestAccountDevicesRefuseWhatIsNotAComputer(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("devices-invalid@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*AccountDevice){
		"id":          func(d *AccountDevice) { d.ID = "laptop" },
		"empty name":  func(d *AccountDevice) { d.Name = " " },
		"long name":   func(d *AccountDevice) { d.Name = strings.Repeat("a", 65) },
		"platform":    func(d *AccountDevice) { d.Platform = "ios" },
		"short key":   func(d *AccountDevice) { d.EndpointID = strings.Repeat("ab", 16) },
		"not hex key": func(d *AccountDevice) { d.EndpointID = strings.Repeat("zz", 32) },
	} {
		device := testDevice(1)
		change(&device)
		if _, err := database.HelloAccountDevice(ctx, user.ID, "", device); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("%s: error = %v, want ErrSpaceInvalid", name, err)
		}
	}
	if devices, _ := database.AccountDevices(ctx, user.ID); len(devices) != 0 {
		t.Fatalf("invalid hellos stored devices: %#v", devices)
	}
}

func TestAccountDevicesFollowTheAccountsDeviceLimit(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("devices-limit@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	if err := database.SetAccountLimits(ctx, user.ID, AccountLimits{Devices: limit(0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(1)); !errors.Is(err, ErrDeviceLimit) {
		t.Fatalf("an account not set up for use registered a computer: %v", err)
	}

	if err := database.SetAccountLimits(ctx, user.ID, AccountLimits{Devices: limit(2)}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2} {
		if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(n)); err != nil {
			t.Fatalf("device %d within the limit: %v", n, err)
		}
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(3)); !errors.Is(err, ErrDeviceLimit) {
		t.Fatalf("a third computer past a limit of two: %v", err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(2)); err != nil {
		t.Fatalf("a known computer at the limit must still say hello: %v", err)
	}
	replaced := testDevice(3)
	replaced.EndpointID = testDevice(2).EndpointID
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", replaced); err != nil {
		t.Fatalf("a computer that keeps its key under a new id takes its old place: %v", err)
	}

	if err := database.SetAccountLimits(ctx, user.ID, AccountLimits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", testDevice(4)); err != nil {
		t.Fatalf("no limit means unlimited: %v", err)
	}
	if devices, _ := database.AccountDevices(ctx, user.ID); len(devices) != 3 {
		t.Fatalf("devices = %#v, want 3", devices)
	}
}

func TestRemovingAnAccountDeviceSignsItOut(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("devices-remove@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	hash := security.HashToken("devices-remove-session")
	if err := database.CreateSession(hash, user.ID); err != nil {
		t.Fatal(err)
	}
	keep := security.HashToken("devices-keep-session")
	if err := database.CreateSession(keep, user.ID); err != nil {
		t.Fatal(err)
	}
	sessionID := security.SessionPublicIDFromHash(hash)
	if _, err := database.HelloAccountDevice(ctx, user.ID, sessionID, testDevice(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.HelloAccountDevice(ctx, user.ID, security.SessionPublicIDFromHash(keep), testDevice(2)); err != nil {
		t.Fatal(err)
	}

	other, err := database.CreateUser("devices-remove-other@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RemoveAccountDevice(ctx, other.ID, testDevice(1).ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("another account removed this account's computer: %v", err)
	}

	removed, err := database.RemoveAccountDevice(ctx, user.ID, testDevice(1).ID)
	if err != nil {
		t.Fatalf("RemoveAccountDevice() error = %v", err)
	}
	if !removed.SignedOut || removed.SessionID != sessionID || removed.EndpointID != testDevice(1).EndpointID {
		t.Fatalf("removed = %#v", removed)
	}
	TestingClearSessionCache()
	if userID, err := database.GetSessionUserID(hash); err != nil || userID != "" {
		t.Fatalf("the removed computer's session still signs in: %q, %v", userID, err)
	}
	if userID, err := database.GetSessionUserID(keep); err != nil || userID != user.ID {
		t.Fatalf("removing one computer signed out another: %q, %v", userID, err)
	}
	devices, err := database.AccountDevices(ctx, user.ID)
	if err != nil || len(devices) != 1 || devices[0].ID != testDevice(2).ID {
		t.Fatalf("devices after removal = %#v, %v", devices, err)
	}
	if _, err := database.RemoveAccountDevice(ctx, user.ID, testDevice(1).ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("removing twice: %v", err)
	}
}

func TestRelayLetsInOnlyComputersOfActiveAccounts(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	user, err := database.CreateUser("devices-relay@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	device := testDevice(0xab)
	if _, err := database.HelloAccountDevice(ctx, user.ID, "", device); err != nil {
		t.Fatal(err)
	}
	for endpoint, want := range map[string]bool{
		device.EndpointID:                  true,
		testDevice(0xcd).EndpointID:        false,
		"":                                 false,
		strings.ToUpper(device.EndpointID): false,
		"'; SELECT 1; --":                  false,
	} {
		got, err := database.RelayEndpointAllowed(ctx, endpoint)
		if err != nil || got != want {
			t.Errorf("RelayEndpointAllowed(%q) = %v, %v, want %v", endpoint, got, err, want)
		}
	}
	if err := database.SuspendAccount(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := database.RelayEndpointAllowed(ctx, device.EndpointID); err != nil || got {
		t.Fatalf("a suspended account's computer got through the relay: %v, %v", got, err)
	}
}
