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
)

func underPath(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func isLongLivedRequest(r *http.Request) bool {
	return IsWebSocketRequest(r) || underPath(r.URL.Path, roomsPath) || underPath(r.URL.Path, callsSignalPath)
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
