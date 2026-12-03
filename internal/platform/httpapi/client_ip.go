package api

import (
	"net"
	"net/http"
	"strings"
)

var trustedProxyNetworks = func() []*net.IPNet {
	var networks []*net.IPNet
	for _, entry := range []string{
		"127.0.0.0/8", "::1/128",
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
		"169.254.0.0/16", "fe80::/10", "fc00::/7",
	} {
		_, network, _ := net.ParseCIDR(entry)
		networks = append(networks, network)
	}
	return networks
}()

func isTrustedProxyAddress(address string) bool {
	ip := net.ParseIP(strings.TrimSpace(address))
	if ip == nil {
		return false
	}
	for _, network := range trustedProxyNetworks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func ClientIPFromRequest(r *http.Request) string {
	remote := remoteHostFromRequest(r)
	if !isTrustedProxyAddress(remote) {
		return remote
	}
	if cloudflare := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(cloudflare) != nil {
		return cloudflare
	}
	if forwarded := forwardedClientIP(r.Header.Get("X-Forwarded-For")); forwarded != "" {
		return forwarded
	}
	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(realIP) != nil {
		return realIP
	}
	return remote
}

func forwardedClientIP(header string) string {
	parts := strings.Split(header, ",")
	for index := len(parts) - 1; index >= 0; index-- {
		candidate := strings.TrimSpace(parts[index])
		if candidate == "" {
			continue
		}
		if host, _, err := net.SplitHostPort(candidate); err == nil {
			candidate = host
		}
		candidate = strings.Trim(candidate, "[]")
		if net.ParseIP(candidate) == nil {
			return ""
		}
		if isTrustedProxyAddress(candidate) {
			continue
		}
		return candidate
	}
	return ""
}

func remoteHostFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	if remote := strings.TrimSpace(r.RemoteAddr); remote != "" {
		return remote
	}
	return "unknown"
}
