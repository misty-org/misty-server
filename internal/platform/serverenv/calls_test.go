package serverenv

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestCallsAreReachedThroughTheAPIsOwnHostname(t *testing.T) {
	if got := LiveKitURL(" Misty.Example.com "); got != "wss://misty.example.com/v1/calls" {
		t.Errorf("LiveKitURL = %q", got)
	}
}

func TestProductionAlwaysDerivesCalls(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	values := map[string]string{
		APISecretName:       secret,
		"MISTY_URL":         "Misty.Example.com",
		"MISTY_ENVIRONMENT": "production",
	}
	defaults, err := Defaults(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	if defaults["LIVEKIT_URL"] != "wss://misty.example.com/v1/calls" {
		t.Fatalf("LIVEKIT_URL = %q", defaults["LIVEKIT_URL"])
	}
	if defaults["LIVEKIT_API_KEY"] != LiveKitAPIKey || len(defaults["LIVEKIT_API_SECRET"]) != 64 {
		t.Fatalf("LiveKit key and secret = %q, %q", defaults["LIVEKIT_API_KEY"], defaults["LIVEKIT_API_SECRET"])
	}
}
