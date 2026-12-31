package provider

import (
	"context"
	"net/http"
	"strings"
)

type ResponsesBridge interface {
	PrepareTurn(context.Context, Input) (*PreparedTurn, error)
}

// Body is the effective, uncompressed HTTP body. Derive the upgrade after
// injecting the final session header, without consuming the fallback request.
type PreparedTurn struct {
	Stable  [32]byte
	HTTP    *http.Request
	Body    []byte
	Upgrade func(context.Context) (*http.Request, error)
	Create  func(parent string, suffix []byte) ([]byte, error)
}

const ResponsesLiteKey = "ws_request_header_x_openai_internal_codex_responses_lite"

func IsResponsesLite(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "true")
}

func FilterResponsesHeaders(h http.Header, operation string) {
	const lite = "X-OpenAI-Internal-Codex-Responses-Lite"
	const beta = "responses_websockets=2026-02-06"
	flags, capabilities := h.Values(lite), h.Values("OpenAI-Beta")
	h.Del(lite)
	h.Del("OpenAI-Beta")
	if (operation == "responses" || operation == "responses-ws") && len(flags) == 1 && IsResponsesLite(flags[0]) {
		h.Set(lite, "true")
	}
	if operation == "responses-ws" {
		for _, line := range capabilities {
			for token := range strings.SplitSeq(line, ",") {
				if strings.TrimSpace(token) == beta {
					h.Set("OpenAI-Beta", beta)
					return
				}
			}
		}
	}
}
