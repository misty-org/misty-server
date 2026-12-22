package push

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRelayOriginsArePublicNamesOnly(t *testing.T) {
	for _, good := range []string{"misty.example.com", "misty.example.com:8443", "push.mistysys.com"} {
		if origin, err := RelayOrigin(good); err != nil || origin != good {
			t.Errorf("%q refused: %v", good, err)
		}
	}
	for _, bad := range []string{"", "localhost", "misty", "127.0.0.1", "10.1.2.3", "[::1]", "router.local", "misty.internal",
		"Misty.example.com", "misty.example.com/x", "misty.example.com:0", "misty.example.com:99999", "misty.example.com:080",
		"user@misty.example.com", "misty.example.com.", " misty.example.com"} {
		if _, err := RelayOrigin(bad); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

func TestTheRelayKeyDocumentIsStrict(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	raw, _ := json.Marshal(NewRelayKey("misty.example.com", key))
	public, err := ParseRelayKey(raw, "misty.example.com")
	if err != nil || !public.Equal(key.Public().(ed25519.PublicKey)) {
		t.Fatalf("parse: %v", err)
	}
	if _, err := ParseRelayKey(raw, "other.example.com"); err == nil {
		t.Fatal("a key published for another origin was taken")
	}
	for _, bad := range []string{`{"v":2,"origin":"misty.example.com","key":"AAAA"}`, `{"v":1,"origin":"misty.example.com","key":"AAAA"}`,
		strings.TrimSuffix(string(raw), "}") + `,"extra":1}`, string(raw) + string(raw)} {
		if _, err := ParseRelayKey([]byte(bad), "misty.example.com"); err == nil {
			t.Errorf("%s taken", bad)
		}
	}
}

func TestARelaySignatureCoversRouteOriginTimeAndBody(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"relink":false}`)
	request := httptest.NewRequest(http.MethodPost, "https://push.mistysys.com"+RelayLinkRoute, nil)
	if err := SignRelayRequest(request, RelayLinkRoute, "misty.example.com", key, body, now); err != nil {
		t.Fatal(err)
	}
	signature, err := ReadRelaySignature(request, body, now.Add(time.Minute))
	if err != nil || !signature.VerifiedBy(key.Public().(ed25519.PublicKey)) || signature.Origin != "misty.example.com" {
		t.Fatalf("round trip: %v", err)
	}
	if again, _ := ReadRelaySignature(request, []byte(`{"relink":true}`), now); again.VerifiedBy(key.Public().(ed25519.PublicKey)) {
		t.Fatal("a changed body verified")
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if signature.VerifiedBy(other.Public().(ed25519.PublicKey)) {
		t.Fatal("another key verified")
	}
	if _, err := ReadRelaySignature(request, body, now.Add(RelayClockSkew+time.Second)); err == nil {
		t.Fatal("an old signature was read")
	}
	request.Header.Set(RelayHeaderOrigin, "10.0.0.1")
	if _, err := ReadRelaySignature(request, body, now); err == nil {
		t.Fatal("a private origin was read")
	}
}
