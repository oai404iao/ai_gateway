package target

import "testing"

func TestNormalizeBase(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://EXAMPLE.TEST:443/v1/":        "https://example.test/v1",
		"http://example.test:80":              "http://example.test",
		"https://[::1]:443/v1/":               "https://[::1]/v1",
		"https://example.test:555/a/../v1///": "https://example.test:555/v1",
		"https://example.test/a//b/%761":      "https://example.test/a//b/%761",
	} {
		if got, err := NormalizeBase(in); err != nil || got != want {
			t.Errorf("%q => %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"https:example.test", "https://u:p@example.test", "https://@example.test", "https://host?", "https://host/#", "http://host:65536", "file:///path", "https://host\\evil", "https://example.test/a b"} {
		if _, err := NormalizeBase(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}
func TestValidHeader(t *testing.T) {
	for _, in := range []string{"Authorization", "CF-Connecting-IP", "forwarded", "x-forwarded-for", "Host", "text:injected", "UPGRADE", "Sec-WebSocket-key", "Content-Length", "Connection", "foo\n"} {
		if ValidHeader(in) {
			t.Errorf("accepted %q", in)
		}
	}
	for _, in := range []string{"Cookie", "X-Api-Key"} {
		if !ValidHeader(in) {
			t.Errorf("rejected %q", in)
		}
	}
}

func TestValidSessionHeader(t *testing.T) {
	for _, name := range []string{
		"", " Foo", "A:B", "x\n", "{{name}}", "Authorization", "COOKIE", "X-Api-Key", "user-Agent", "Originator",
		"X-Client-Request-Id", "X-Forwarded-For", "X-Stainless-OS", "Content-Type", "OpenAI-Beta", "X-Gateway-Client",
		"X-Authorization", "X-Goog-Api-Key", "Proxy-Authorization", "X-Real-Ip", "Traceparent", "X-Correlation-ID",
		"Content-Range", "If-Range", "Expect", "HTTP2-Settings", "Sec-WebSocket-Protocol", "Accept-Language",
		"Idempotency-Key", "x-Idempotency-KEY",
	} {
		if ValidSessionHeader(name) {
			t.Errorf("accepted %q", name)
		}
	}
	for _, name := range []string{"Session-ID", "session_id", "X-Session-ID", "CommandCodeSessionId", "CommandCode-Session-Id"} {
		if !ValidSessionHeader(name) {
			t.Errorf("rejected %q", name)
		}
	}
}
