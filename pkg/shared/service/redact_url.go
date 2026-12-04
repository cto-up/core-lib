package service

import (
	"net/url"
	"regexp"
	"strings"
)

// capabilityPath matches a path segment that is itself a bearer credential:
// agent-lib's external approval and form links (hub#784).
var capabilityPath = regexp.MustCompile(`(/external/(?:approvals|forms)|/mail-events)/[^/]+`)

// secretQueryKeys name query parameters that carry a credential: Kratos
// recovery and verification links (token, code) and OAuth callbacks.
var secretQueryKeys = map[string]bool{
	"token": true, "code": true, "access_token": true, "refresh_token": true,
	"id_token": true, "secret": true, "password": true, "key": true,
}

// RedactURL returns the path and query of u with every credential replaced, so
// it can be logged or sent to telemetry. Parameter order and the other values
// are kept as received.
func RedactURL(u *url.URL) string {
	path := capabilityPath.ReplaceAllString(u.EscapedPath(), "$1/:token")
	if u.RawQuery == "" {
		return path
	}
	parts := strings.Split(u.RawQuery, "&")
	for i, p := range parts {
		k, _, found := strings.Cut(p, "=")
		if name, err := url.QueryUnescape(k); err == nil && found && secretQueryKeys[strings.ToLower(name)] {
			parts[i] = k + "=[redacted]"
		}
	}
	return path + "?" + strings.Join(parts, "&")
}
