package codex

import (
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func TestPassiveErrors(t *testing.T) {
	t.Parallel()
	p := Provider{}
	for _, tc := range []struct {
		status     int
		code, want string
	}{
		{429, "", "rate_limit"}, {429, "usage_limit_reached", "quota"},
		{429, "insufficient_quota", "quota"}, {200, "usage_not_included", "subscription"},
		{200, "workspace_owner_credits_depleted", "credits"}, {429, "workspace_member_credits_depleted", "credits"},
		{429, "credit_balance_exhausted", "credits"}, {429, "spend_limit_reached", "spend_cap"}, {401, "invalid_token", "auth"}, {503, "", ""},
	} {
		if got := provider.ClassifyError(p, tc.status, tc.code, nil); got != tc.want {
			t.Errorf("%d %s: %s", tc.status, tc.code, got)
		}
	}
	h := http.Header{"X-Codex-Active-Limit": {"codex_spark"}}
	if got := provider.ClassifyError(p, 429, "usage_limit_reached", h); got != "model" {
		t.Fatalf("model limit: %s", got)
	}
	h.Set("X-Codex-Active-Limit", "codex")
	if got := provider.ClassifyError(p, 429, "usage_limit_reached", h); got != "subscription" {
		t.Fatalf("active plan: %s", got)
	}
	h.Set("X-Codex-Rate-Limit-Reached-Type", "workspace_member_credits_depleted")
	if got := provider.ClassifyError(p, 429, "usage_limit_reached", h); got != "credits" {
		t.Fatalf("workspace credits: %s", got)
	}
	f := p.Observer("responses-ws", true).WebSocket([]byte(`{"type":"error","error":{"type":"usage_limit_reached","code":"spend_limit_reached"}}`))
	if f.Terminal != "failed" || provider.ClassifyError(p, 200, f.FailureCode(), nil) != "spend_cap" {
		t.Fatalf("missed WS limit: %+v", f)
	}
}

func TestBalanceIsNotRequestCost(t *testing.T) {
	t.Parallel()
	h := http.Header{"X-Codex-Credits-Balance": {"3.25"}}
	f := upstream.Facts{TerminalFrame: `{"response":{"usage_metadata":{"amount":"0.25"}}}`}
	if got := provider.ObserveFunding(Provider{}, h, f); got != (provider.FundingObservation{}) {
		t.Fatalf("unconfirmed charge: %+v", got)
	}
}

func TestSpecificQuotaTypePreservesErrorCode(t *testing.T) {
	t.Parallel()
	p := Provider{}
	f := p.Observer("responses-ws", true).WebSocket([]byte(`{"type":"error","error":{"type":"workspace_member_credits_depleted","code":"usage_limit_reached"}}`))
	if f.Terminal != "failed" || f.ErrorCode != "usage_limit_reached" || provider.ClassifyError(p, 429, f.FailureCode(), nil) != "credits" {
		t.Fatalf("lost quota scope or original code: %+v", f)
	}
}

func TestUsageLimitTypeWithUnknownCode(t *testing.T) {
	t.Parallel()
	p := Provider{}
	body := []byte(`{"type":"error","error":{"type":"usage_limit_reached","code":"different_code"}}`)
	obs := p.Observer("responses", false)
	obs.SetStatus(429)
	obs.Push(body)
	f := obs.Finish()
	if f.ErrorCode != "different_code" || provider.ClassifyError(p, 429, f.FailureCode(), nil) != "quota" {
		t.Fatalf("lost HTTP error detail or type: %+v", f)
	}
	f = p.Observer("responses-ws", true).WebSocket(body)
	if f.Terminal != "failed" || f.FailureCode() != "usage_limit_reached" {
		t.Fatalf("missed WS limit: %+v", f)
	}
}

func TestUsageSources(t *testing.T) {
	t.Parallel()
	const usage = `"usage":{"input_tokens":4,"output_tokens":1,"codex_rollout_budget_units":"bad"}`
	for body, want := range map[string]string{
		`"response":{"id":"ok"},` + usage:                                                         "final",
		`"response":{"id":"ok",` + usage + `}`:                                                    "final",
		`"response":{"id":"ok"},"message":{` + usage + `}`:                                        "final",
		`"response":{"id":"ok",` + usage + `},` + usage:                                           "final",
		`"response":{"id":"ok",` + usage + `},"usage":{"input_tokens":5,"output_tokens":1}`:       "partial",
		`"response":{"id":"ok",` + usage + `,"service_tier":"priority"},"service_tier":"default"`: "partial",
		`"response":{"id":"ok",` + usage + `,"service_tier":4}`:                                   "partial",
	} {
		o := Provider{}.Observer("responses", true)
		o.Push([]byte(`data: {"type":"response.completed",` + body + "}\n\n"))
		f := o.Finish()
		if f.UsageState != want || f.Usage == nil || f.Usage.InputTokens != 4 || f.Usage.OutputTokens != 1 {
			t.Errorf("%s: %+v", body, f)
		}
	}
}
