package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

func derivedKey(t *testing.T, name string) string {
	t.Helper()
	key, _ := serverenv.Lookup(name)
	root := make([]byte, 32)
	source, _ := key.Source(root)
	value, err := key.Value(source, 1)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func appleKeyText(t *testing.T) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func baseSettings(t *testing.T) map[string]string {
	return map[string]string{
		"MISTY_PUSH_VAPID_KEY": derivedKey(t, "MISTY_PUSH_VAPID_KEY"),
		"MISTY_URL":            "misty.example.com",
	}
}

func with(values map[string]string, extra ...string) map[string]string {
	out := map[string]string{}
	for name, value := range values {
		out[name] = value
	}
	for index := 0; index+1 < len(extra); index += 2 {
		out[extra[index]] = extra[index+1]
	}
	return out
}

func TestUnconfiguredApplePushLeavesAppleOff(t *testing.T) {
	cfg, err := ParseConfig(baseSettings(t))
	if err != nil || cfg.Apple != AppleOff || cfg.Subject != "https://misty.example.com" || cfg.VAPID == nil {
		t.Fatalf("unconfigured: %+v %v", cfg, err)
	}
	if senders := NewSenders(cfg); senders.Apple != nil || senders.WebPush == nil {
		t.Fatal("unconfigured still sends to Apple, or Android has no sender")
	}
}

func TestDirectNeedsEveryAppleValueInAPNsEnv(t *testing.T) {
	direct := with(baseSettings(t), "APNS_TEAM_ID", "7D6BVN4W87", "APNS_KEY_ID", "ABCDE12345", "APNS_BUNDLE_ID", "com.mistysys.mobile",
		"APNS_PRIVATE_KEY", appleKeyText(t))
	cfg, err := ParseConfig(direct)
	if err != nil || cfg.Apple != AppleDirect || cfg.AppleKey == nil || cfg.TeamID != "7D6BVN4W87" {
		t.Fatalf("direct: %v", err)
	}
	if senders := NewSenders(cfg); senders.Apple == nil {
		t.Fatal("direct has no Apple sender")
	}
	oneLine := strings.Join(strings.Fields(strings.NewReplacer("-----BEGIN PRIVATE KEY-----", "", "-----END PRIVATE KEY-----", "").Replace(direct["APNS_PRIVATE_KEY"])), "")
	if _, err := ParseConfig(with(direct, "APNS_PRIVATE_KEY", oneLine)); err != nil {
		t.Fatalf("the key's body on one line = %v", err)
	}
	if _, err := ParseConfig(with(direct, "APNS_PRIVATE_KEY", strings.ReplaceAll(direct["APNS_PRIVATE_KEY"], "\n", `\n`))); err != nil {
		t.Fatalf("the key with escaped newlines = %v", err)
	}
	for name, bad := range map[string]string{
		"APNS_TEAM_ID":     "team",
		"APNS_KEY_ID":      "abcde12345",
		"APNS_BUNDLE_ID":   "mobile",
		"APNS_PRIVATE_KEY": base64.StdEncoding.EncodeToString([]byte("not a key")),
	} {
		if _, err := ParseConfig(with(direct, name, bad)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("direct with %s=%q = %v", name, bad, err)
		}
	}
	for _, name := range []string{"APNS_TEAM_ID", "APNS_KEY_ID", "APNS_BUNDLE_ID", "APNS_PRIVATE_KEY"} {
		if _, err := ParseConfig(with(direct, name, "")); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("direct without %s = %v", name, err)
		}
	}
}

func TestOnlyDirectModeAndValidVAPIDAreAccepted(t *testing.T) {
	base := baseSettings(t)
	for _, mode := range []string{"relay", "off", "on", "Direct", "apns"} {
		if _, err := ParseConfig(with(base, "MISTY_PUSH_APPLE", mode)); err == nil || !strings.Contains(err.Error(), "MISTY_PUSH_APPLE") {
			t.Errorf("mode %q = %v", mode, err)
		}
	}
	if _, err := ParseConfig(with(base, "MISTY_URL", "")); err == nil || !strings.Contains(err.Error(), "MISTY_URL") {
		t.Errorf("without MISTY_URL = %v", err)
	}
	if _, err := ParseConfig(with(base, "MISTY_PUSH_VAPID_KEY", derivedKey(t, "MISTY_PUSH_SIGNING_KEY"))); err == nil {
		t.Fatal("an Ed25519 key was taken as the VAPID key")
	}
	cfg, err := ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	public, err := VAPIDPublicKey(cfg.VAPID)
	if raw, _ := base64.RawURLEncoding.DecodeString(public); err != nil || len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("VAPID public key %q %v", public, err)
	}
}
