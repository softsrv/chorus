package middleware

import (
	"net"
	"net/http"
	"strings"
)

// ClientIP returns the client's IP address as a string.
//
// When trustedProxies > 0 it reads X-Forwarded-For from the right: each
// trusted proxy appends the address it received the request from, so the
// entry trustedProxies places from the right end is the one the outermost
// trusted proxy recorded. Entries to its left were supplied by the client and
// are ignored, since a client can put anything there. For example, Cloud Run
// turns a client-sent "X-Forwarded-For: 1.2.3.4" into "1.2.3.4, <client>",
// and with trustedProxies = 1 this returns <client>.
//
// If the header is missing, has fewer entries than trustedProxies, or the
// chosen entry is empty, it falls back to the connection's RemoteAddr with the
// port stripped. Pass trustedProxies = 0 when the service is exposed directly
// to the internet so X-Forwarded-For is ignored entirely.
//
// This is the single source of truth for client-IP extraction, used by both the
// rate limiters and request device-metadata capture.
func ClientIP(r *http.Request, trustedProxies int) string {
	if trustedProxies > 0 {
		if ip := forwardedIP(r.Header.Values("X-Forwarded-For"), trustedProxies); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// forwardedIP returns the entry trustedProxies places from the right of the
// combined X-Forwarded-For values, or "" when there are too few entries.
// Multiple header lines are treated as one comma-separated list, in order.
func forwardedIP(values []string, trustedProxies int) string {
	var entries []string
	for _, v := range values {
		entries = append(entries, strings.Split(v, ",")...)
	}
	i := len(entries) - trustedProxies
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(entries[i])
}
