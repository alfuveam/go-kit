package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedRealIP sets RemoteAddr from X-Forwarded-For / X-Real-IP only when the connection
// comes from loopback or a private network (the nginx proxy in Docker). Anyone else could
// forge the header to dodge the per-visitor click and contact deduplication.
func TrustedRealIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			if peer, err := netip.ParseAddr(host); err == nil && (peer.IsLoopback() || peer.IsPrivate()) {
				if ip := forwarded(r); ip != "" {
					r.RemoteAddr = net.JoinHostPort(ip, "0")
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func forwarded(r *http.Request) string {
	// The left-most X-Forwarded-For entry is the client as seen by the first proxy.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if _, err := netip.ParseAddr(first); err == nil {
			return first
		}
	}
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		if _, err := netip.ParseAddr(real); err == nil {
			return real
		}
	}
	return ""
}
