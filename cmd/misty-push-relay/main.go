package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/misty-org/misty-server/internal/platform/push"
)

var (
	appleIDPattern  = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	bundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	requiredNames   = []string{"APNS_TEAM_ID", "APNS_KEY_ID", "APNS_BUNDLE_ID", "APNS_PRIVATE_KEY",
		"MISTY_PUSH_RELAY_LISTEN", "MISTY_PUSH_RELAY_DATA"}
)

type settings struct {
	Listen   string
	Data     string
	TeamID   string
	KeyID    string
	BundleID string
	AppleKey *ecdsa.PrivateKey
}

func readSettings(getenv func(string) string) (settings, error) {
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	var missing []string
	for _, name := range requiredNames {
		if get(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return settings{}, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	s := settings{Listen: get("MISTY_PUSH_RELAY_LISTEN"), Data: get("MISTY_PUSH_RELAY_DATA"),
		TeamID: get("APNS_TEAM_ID"), KeyID: get("APNS_KEY_ID"), BundleID: get("APNS_BUNDLE_ID")}
	if !appleIDPattern.MatchString(s.TeamID) {
		return settings{}, errors.New("APNS_TEAM_ID must be the 10-character Apple team ID")
	}
	if !appleIDPattern.MatchString(s.KeyID) {
		return settings{}, errors.New("APNS_KEY_ID must be the 10-character ID of the APNs key")
	}
	if len(s.BundleID) > 155 || !bundleIDPattern.MatchString(s.BundleID) {
		return settings{}, errors.New("APNS_BUNDLE_ID must be the app's bundle ID, such as com.mistysys.mobile")
	}
	key, err := push.AppleKey(get("APNS_PRIVATE_KEY"))
	if err != nil {
		return settings{}, fmt.Errorf("APNS_PRIVATE_KEY %v", err)
	}
	s.AppleKey = key
	if _, _, err := net.SplitHostPort(s.Listen); err != nil {
		return settings{}, errors.New("MISTY_PUSH_RELAY_LISTEN must be an address such as 0.0.0.0:8092")
	}
	if !strings.HasPrefix(s.Data, "/") {
		return settings{}, errors.New("MISTY_PUSH_RELAY_DATA must be an absolute folder")
	}
	return s, nil
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("misty-push-relay: %v", err)
	}
}

func run() error {
	s, err := readSettings(os.Getenv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Data, 0o700); err != nil {
		return err
	}
	origins, err := openOriginBook(s.Data)
	if err != nil {
		return err
	}
	sealer, err := openSealer(s.Data)
	if err != nil {
		return err
	}
	relay := newRelay(origins, sealer, push.NewAPNs(s.TeamID, s.KeyID, s.BundleID, s.AppleKey), fetchRelayKey)
	server := &http.Server{Addr: s.Listen, Handler: relay.routes(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 20 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	log.Printf("misty-push-relay: listening on %s for %d linked servers", s.Listen, origins.count())
	select {
	case err := <-failed:
		return err
	case <-stop.Done():
	}
	shutdown, done := context.WithTimeout(context.Background(), 20*time.Second)
	defer done()
	return server.Shutdown(shutdown)
}
