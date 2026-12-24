package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const InternalHopHeader = "X-Misty-Internal-Hop"

var ErrInternalURLBlocked = errors.New("internal URL must target a private or loopback host")

func IsPrivateInternalAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate()
}

func IsPrivateInternalHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return IsPrivateInternalAddr(addr)
}

func ParseInternalURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("MISTY_INTERNAL_URL must be an absolute http(s) URL without path or query: %q", raw)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("MISTY_INTERNAL_URL must use http or https: %q", raw)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return nil, fmt.Errorf("MISTY_INTERNAL_URL must not include a path: %q", raw)
	}
	if !IsPrivateInternalHost(parsed.Hostname()) {
		return nil, fmt.Errorf("%w: %q", ErrInternalURLBlocked, raw)
	}
	return &url.URL{Scheme: scheme, Host: parsed.Host}, nil
}

func InternalURLFromEnv() (string, error) {
	parsed, err := ParseInternalURL(config.Getenv("MISTY_INTERNAL_URL"))
	if err != nil || parsed == nil {
		return "", err
	}
	return parsed.String(), nil
}

func newInternalDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return ErrInternalURLBlocked
			}
			addr, err := netip.ParseAddr(host)
			if err != nil || !IsPrivateInternalAddr(addr) {
				return ErrInternalURLBlocked
			}
			return nil
		},
	}
}

func internalDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !IsPrivateInternalHost(host) {
		return nil, ErrInternalURLBlocked
	}
	return newInternalDialer().DialContext(ctx, network, addr)
}

func (s *RealtimeService) SetInternalURL(raw string) error {
	if s == nil {
		return nil
	}
	parsed, err := ParseInternalURL(raw)
	if err != nil {
		return err
	}
	normalized := ""
	if parsed != nil {
		normalized = parsed.String()
	}
	s.Mu.Lock()
	s.internalURL = normalized
	s.Mu.Unlock()
	return nil
}

func (s *RealtimeService) InternalURL() string {
	if s == nil {
		return ""
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	return s.internalURL
}
