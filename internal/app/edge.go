package app

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const (
	roomsPath       = "/v1/collab"
	callsPath       = "/v1/calls"
	callsSignalPath = callsPath + "/rtc"

	accountEventsPath = "/v1/me/events"
)

func underPath(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func isLongLivedRequest(r *http.Request) bool {
	return IsWebSocketRequest(r) || r.URL.Path == accountEventsPath || underPath(r.URL.Path, roomsPath) || underPath(r.URL.Path, callsSignalPath)
}

func edgeHandler(api, rooms, liveKit http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case underPath(r.URL.Path, roomsPath):
			rooms.ServeHTTP(w, r)
		case underPath(r.URL.Path, callsSignalPath):
			liveKit.ServeHTTP(w, r)
		default:
			api.ServeHTTP(w, r)
		}
	})
}

// withLiveElsewhere passes what stays open on to the copies that keep connections, so that this one only answers requests.
func withLiveElsewhere(api http.Handler) (http.Handler, error) {
	target, err := url.Parse(setting("MISTY_LIVE_URL"))
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("MISTY_LIVE_URL must be the address of the live copies when MISTY_ROLE is requests: %q", setting("MISTY_LIVE_URL"))
	}
	live := prefixProxy(target, "")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isLongLivedRequest(r) {
			live.ServeHTTP(w, r)
			return
		}
		api.ServeHTTP(w, r)
	}), nil
}

func liveKitAdminURLFromEnv() (*url.URL, error) {
	admin := strings.TrimSpace(config.Getenv("LIVEKIT_ADMIN_URL"))
	target, err := url.Parse(admin)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("LIVEKIT_ADMIN_URL must be an absolute URL: %q", admin)
	}
	return target, nil
}

func liveKitProxyFromEnv() (http.Handler, error) {
	target, err := liveKitAdminURLFromEnv()
	if err != nil {
		return nil, err
	}
	return prefixProxy(target, callsPath), nil
}

func prefixProxy(target *url.URL, prefix string) http.Handler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 128
	transport.MaxIdleConnsPerHost = 32
	transport.ResponseHeaderTimeout = 15 * time.Second
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(target)
			path := strings.TrimPrefix(out.In.URL.Path, prefix)
			if path == "" {
				path = "/"
			}
			out.Out.URL.Path = strings.TrimRight(target.Path, "/") + path
			out.Out.URL.RawPath = ""
			out.SetXForwarded()
		},
	}
}
