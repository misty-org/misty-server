package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeAccounts struct {
	accounts bool
	invited  map[string]bool
}

func (s fakeAccounts) AnyAccount(context.Context) (bool, error) { return s.accounts, nil }
func (s fakeAccounts) PendingAccountInvitation(_ context.Context, email string) (bool, error) {
	return s.invited[email], nil
}

func TestOpenSignupLetsAnyoneIn(t *testing.T) {
	ctx := context.Background()
	t.Setenv("MISTY_OPEN_SIGNUP", "on")
	if allowed, _ := registrationAllowed(ctx, fakeAccounts{accounts: true}, "anyone@example.com"); !allowed {
		t.Fatal("open signup refused someone")
	}
	for _, value := range []string{"off", "1", "true"} {
		t.Setenv("MISTY_OPEN_SIGNUP", value)
		if allowed, _ := registrationAllowed(ctx, fakeAccounts{accounts: true}, "anyone@example.com"); allowed {
			t.Fatalf("MISTY_OPEN_SIGNUP=%s let an uninvited account in", value)
		}
	}
}

func TestRegistrationFirstAccountThenInvitationOnly(t *testing.T) {
	t.Setenv("MISTY_OPEN_SIGNUP", "off")
	ctx := context.Background()
	fresh := fakeAccounts{}
	if allowed, _ := registrationAllowed(ctx, fresh, "owner@example.com"); !allowed {
		t.Fatal("the first account was refused")
	}
	used := fakeAccounts{accounts: true, invited: map[string]bool{"guest@example.com": true}}
	if allowed, _ := registrationAllowed(ctx, used, "stranger@example.com"); allowed {
		t.Fatal("an uninvited second account was allowed")
	}
	if allowed, _ := registrationAllowed(ctx, used, "guest@example.com"); !allowed {
		t.Fatal("an invited account was refused")
	}
	recorder := httptest.NewRecorder()
	writeRegistrationClosed(recorder)
	if recorder.Code != 403 || !strings.Contains(recorder.Body.String(), `"code":"registration_closed"`) {
		t.Fatalf("closed response = %d %s", recorder.Code, recorder.Body)
	}
}

func TestSignupLimitsComeFromTheEnvironment(t *testing.T) {
	t.Setenv("MISTY_SIGNUP_LIMITS", "unlimited")
	unlimited, err := signupLimits()
	if err != nil || unlimited.StorageBytes != nil || unlimited.Devices != nil || unlimited.Spaces != nil {
		t.Fatalf("unlimited = %+v %v", unlimited, err)
	}
	t.Setenv("MISTY_SIGNUP_LIMITS", "{}")
	closed, err := signupLimits()
	if err != nil || closed.StorageBytes == nil || *closed.StorageBytes != 0 || closed.Devices == nil || *closed.Devices != 0 || closed.Spaces != nil {
		t.Fatalf("an empty object = %+v %v", closed, err)
	}
	t.Setenv("MISTY_SIGNUP_LIMITS", `{"storage_bytes":5000000000,"devices":null,"spaces":2}`)
	free, err := signupLimits()
	if err != nil || free.StorageBytes == nil || *free.StorageBytes != 5_000_000_000 || free.Devices != nil || free.Spaces == nil || *free.Spaces != 2 {
		t.Fatalf("free plan = %+v %v", free, err)
	}
	for _, bad := range []string{``, `null`, `{"storage":1}`, `{"spaces":-1}`, `not json`} {
		t.Setenv("MISTY_SIGNUP_LIMITS", bad)
		if _, err := signupLimits(); err == nil {
			t.Fatalf("%s was accepted", bad)
		}
	}
}
