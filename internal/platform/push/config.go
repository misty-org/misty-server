package push

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

type AppleMode string

const (
	AppleDirect AppleMode = "direct"
	AppleRelay  AppleMode = "relay"
	AppleOff    AppleMode = "off"
)

const (
	inMistyConf = "misty.conf [server]"
	inAPNsEnv   = "<MISTY_ROOT>/.env/server/apns.env"
	inStack     = "the stack derives it from MISTY_API_SECRET"
)

var (
	appleIDPattern     = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	bundleIDPattern    = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	directOnlySettings = []string{"APNS_TEAM_ID", "APNS_KEY_ID", "APNS_BUNDLE_ID", "APNS_PRIVATE_KEY"}
)

type Config struct {
	Apple      AppleMode
	TeamID     string
	KeyID      string
	BundleID   string
	AppleKey   *ecdsa.PrivateKey
	RelayURL   *url.URL
	VAPID      *ecdsa.PrivateKey
	SigningKey ed25519.PrivateKey
	Subject    string
	Origin     string
}

func pushSettings() map[string]string {
	return map[string]string{
		"MISTY_PUSH_APPLE":       config.Getenv("MISTY_PUSH_APPLE"),
		"MISTY_PUSH_RELAY_URL":   config.Getenv("MISTY_PUSH_RELAY_URL"),
		"APNS_TEAM_ID":           config.Getenv("APNS_TEAM_ID"),
		"APNS_KEY_ID":            config.Getenv("APNS_KEY_ID"),
		"APNS_BUNDLE_ID":         config.Getenv("APNS_BUNDLE_ID"),
		"APNS_PRIVATE_KEY":       config.Getenv("APNS_PRIVATE_KEY"),
		"MISTY_PUSH_VAPID_KEY":   config.Getenv("MISTY_PUSH_VAPID_KEY"),
		"MISTY_PUSH_SIGNING_KEY": config.Getenv("MISTY_PUSH_SIGNING_KEY"),
		"MISTY_URL":              config.Getenv("MISTY_URL"),
	}
}

func ConfigFromEnv() (Config, error) {
	return ParseConfig(pushSettings())
}

func ParseConfig(values map[string]string) (Config, error) {
	get := func(name string) string { return strings.TrimSpace(values[name]) }
	var cfg Config
	var err error
	cfg.Apple = AppleMode(get("MISTY_PUSH_APPLE"))
	set := func(names ...string) []string {
		var out []string
		for _, name := range names {
			if get(name) != "" {
				out = append(out, name)
			}
		}
		return out
	}
	missing := func(names ...string) error {
		for _, name := range names {
			if get(name) == "" {
				return fmt.Errorf("%s is required when APNs push is configured: set it in %s", name, inAPNsEnv)
			}
		}
		return nil
	}
	applePresent := set(directOnlySettings...)
	switch {
	case cfg.Apple != "" && cfg.Apple != AppleDirect:
		return Config{}, fmt.Errorf("MISTY_PUSH_APPLE only supports direct, not %q: remove it or set APNs values in %s", get("MISTY_PUSH_APPLE"), inAPNsEnv)
	case len(applePresent) == 0 && cfg.Apple != AppleDirect:
		cfg.Apple = AppleOff
	default:
		cfg.Apple = AppleDirect
		if err := missing(directOnlySettings...); err != nil {
			return Config{}, err
		}
		cfg.TeamID, cfg.KeyID, cfg.BundleID = get("APNS_TEAM_ID"), get("APNS_KEY_ID"), get("APNS_BUNDLE_ID")
		if !appleIDPattern.MatchString(cfg.TeamID) {
			return Config{}, fmt.Errorf("APNS_TEAM_ID must be your 10-character Apple team ID: set it in %s", inAPNsEnv)
		}
		if !appleIDPattern.MatchString(cfg.KeyID) {
			return Config{}, fmt.Errorf("APNS_KEY_ID must be the 10-character ID of your APNs key: set it in %s", inAPNsEnv)
		}
		if len(cfg.BundleID) > 155 || !bundleIDPattern.MatchString(cfg.BundleID) {
			return Config{}, fmt.Errorf("APNS_BUNDLE_ID must be the app's bundle ID, such as com.mistysys.mobile: set it in %s", inAPNsEnv)
		}
		if cfg.AppleKey, err = AppleKey(get("APNS_PRIVATE_KEY")); err != nil {
			return Config{}, fmt.Errorf("APNS_PRIVATE_KEY %v: set it in %s", err, inAPNsEnv)
		}
	}
	if vapid := get("MISTY_PUSH_VAPID_KEY"); vapid != "" {
		if cfg.VAPID, err = serverenv.P256PrivateKey(vapid); err != nil {
			return Config{}, fmt.Errorf("MISTY_PUSH_VAPID_KEY %v: %s", err, inStack)
		}
	}
	if signing := get("MISTY_PUSH_SIGNING_KEY"); signing != "" {
		if cfg.SigningKey, err = serverenv.Ed25519PrivateKey(signing); err != nil {
			return Config{}, fmt.Errorf("MISTY_PUSH_SIGNING_KEY %v: %s", err, inStack)
		}
	}
	host := strings.ToLower(get("MISTY_URL"))
	if host == "" || strings.Contains(host, "/") {
		return Config{}, fmt.Errorf("MISTY_URL must be the server's bare host name, such as misty.example.com: set it in %s", inMistyConf)
	}
	cfg.Subject = "https://" + host
	cfg.Origin = host
	return cfg, nil
}

func AppleKey(text string) (*ecdsa.PrivateKey, error) {
	text = strings.ReplaceAll(text, `\n`, "\n")
	text = strings.ReplaceAll(text, "-----BEGIN PRIVATE KEY-----", "")
	text = strings.ReplaceAll(text, "-----END PRIVATE KEY-----", "")
	text = strings.Join(strings.Fields(text), "")
	der, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, errors.New("must be the contents of your APNs .p8 key file")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("must be the contents of your APNs .p8 key file")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("must be a P-256 key from Apple")
	}
	return key, nil
}

type Senders struct {
	Apple   Sender
	WebPush Sender
}

func NewSenders(cfg Config) Senders {
	var senders Senders
	if cfg.VAPID != nil {
		senders.WebPush = NewWebPush(cfg.VAPID, cfg.Subject)
	}
	if cfg.Apple == AppleDirect {
		senders.Apple = NewAPNs(cfg.TeamID, cfg.KeyID, cfg.BundleID, cfg.AppleKey)
	}
	return senders
}
