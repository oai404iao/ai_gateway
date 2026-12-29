package target

import (
	"slices"
	"strings"
)

func ValidSessionHeader(name string) bool {
	if !ValidHeader(name) {
		return false
	}
	name = strings.ToLower(name)
	switch name {
	case "session-id", "session_id", "x-session-id":
		return true
	case "cookie", "set-cookie", "api-key", "apikey", "x-api-key", "x-apikey", "x-goog-api-key", "x-auth-token", "x-access-token",
		"x-authorization", "x-provider-authorization", "www-authenticate", "authentication-info", "signature", "signature-input",
		"x-gateway-client", "origin", "referer", "x-correlation-id", "x-trace-id", "request-id", "x-idempotency-key",
		"x-grok-client-identifier", "x-zcode-app-version", "x-title",
		"expect", "http2-settings", "max-forwards", "date", "cache-control", "pragma", "priority",
		"if-match", "if-none-match", "if-range", "if-modified-since", "if-unmodified-since":
		return false
	}
	for _, prefix := range contract.Headers.Prefixes {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	for _, prefix := range []string{"x-forwarded-", "proxy-", "content-", "accept-", "sec-"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return !slices.Contains(contract.Headers.Allow, name)
}
