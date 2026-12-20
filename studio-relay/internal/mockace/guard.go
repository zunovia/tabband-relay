package mockace

import (
	"net/http"
	"net/netip"
	"strings"
)

// The same rules as ACE Music's daemon/guard.rs (without ACEMUSIC_ALLOWED_HOSTS):
// only a loopback Host is served, and a state-changing request whose Origin is
// another site is refused. This is what makes a wrong Host rewrite in the relay
// show up as a 403 in tests.

var desktopOrigins = []string{"tauri://localhost", "http://tauri.localhost", "https://tauri.localhost"}

// hostName gives the name part of a Host value: "[::1]:23765" -> "[::1]".
func hostName(host string) string {
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end >= 0 {
			return host[:end+1]
		}
		return host
	}
	if i := strings.LastIndex(host, ":"); i >= 0 {
		return host[:i]
	}
	return host
}

func loopback(name string) bool {
	if strings.EqualFold(name, "localhost") {
		return true
	}
	name = strings.TrimSuffix(strings.TrimPrefix(name, "["), "]")
	a, err := netip.ParseAddr(name)
	return err == nil && a.IsLoopback()
}

// refuse returns the 403 message for a request that must not reach the API, or "".
func refuse(method, host string, origin string, hasOrigin bool) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return "Host header required"
	}
	if !loopback(hostName(host)) {
		return "Host not allowed"
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return ""
	}
	if !hasOrigin {
		return ""
	}
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if scheme, authority, ok := strings.Cut(origin, "://"); ok {
		if (scheme == "http" || scheme == "https") && strings.EqualFold(authority, host) {
			return ""
		}
	}
	for _, d := range desktopOrigins {
		if origin == d {
			return ""
		}
	}
	return "Cross-origin request refused"
}
