package codex

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func (Provider) Observer(op string, sse bool) upstream.Observation {
	o := upstream.NewObserver(op, sse)
	o.FailureCode = failureCode
	if op == "responses" || op == "responses-ws" {
		o.Classify = func(m map[string]any) upstream.Disposition { return classify(m, op == "responses-ws") }
		o.CompareUsageSources = true
		o.MetadataControl = func(kind string) bool { return kind == "codex.response.metadata" || kind == "codex.rate_limits" }
	}
	return o
}

func failureCode(code, typ string) string {
	if code == "" {
		return typ
	}
	if typ == "" || typ == code {
		return code
	}
	kind := provider.ClassifyError(Provider{}, 0, code, nil)
	typeKind := (Provider{}).ClassifyError(0, typ, nil)
	specific := typeKind == "credits" || typeKind == "subscription" || typeKind == "spend_cap"
	if kind == "" && typeKind != "" || kind == "quota" && specific {
		return typ
	}
	return code
}

func classify(m map[string]any, ws bool) upstream.Disposition {
	r, _ := m["response"].(map[string]any)
	switch m["type"] {
	case "response.created", "response.in_progress":
		return upstream.Metadata
	case "response.failed":
		return upstream.Failed
	case "response.incomplete":
		details, _ := r["incomplete_details"].(map[string]any)
		if details["reason"] != "interrupted" {
			return upstream.Failed
		}
		fallthrough
	case "response.completed":
		if m["response"] == nil {
			return upstream.Ignore
		}
		if !validCompletion(r) {
			return upstream.Invalid
		}
		return upstream.Complete
	case "error":
		e, _ := m["error"].(map[string]any)
		code, _ := e["code"].(string)
		typ, _ := e["type"].(string)
		code = failureCode(code, typ)
		if code == "" {
			code, _ = m["code"].(string)
		}
		if provider.ClassifyError(Provider{}, 0, code, nil) != "" {
			return upstream.Failed
		}
		switch code {
		case "policy_capacity_unavailable", "server_is_overloaded",
			"invalid_prompt",
			"misalignment_policy_violation",
			"inference_hook_denied", "context_length_exceeded",
			"invalid_access_program", "unsupported_access_program", "content_policy_violation",
			"cyber_policy", "bio_policy", "access_program_not_enabled",
			"budget_reached", "audio_too_large", "audio_too_short",
			"invalid_audio", "invalid_audio_data", "invalid_audio_format",
			"missing_audio_sample_rate", "flex_unavailable", "model_not_found":
			return upstream.Failed
		}
		if ws {
			raw, ok := m["status"]
			if !ok {
				raw = m["status_code"]
			}
			n, _ := raw.(json.Number)
			status, _ := n.Int64()
			if code == "websocket_connection_limit_reached" || code == "previous_response_not_found" || status >= 100 && status < 600 && (status < 200 || status >= 300) {
				return upstream.Failed
			}
		}
	}
	return upstream.Ignore
}

func validCompletion(r map[string]any) bool {
	if _, ok := r["id"].(string); !ok {
		return false
	}
	if _, ok := r["end_turn"].(bool); r["end_turn"] != nil && !ok {
		return false
	}
	return true
}

func (Provider) ClassifyError(status int, code string, h http.Header) string {
	switch code {
	case "workspace_member_usage_limit_reached", "workspace_owner_usage_limit_reached",
		"spend_limit_reached", "api_key_spend_limit_exceeded", "project_spend_limit_exceeded", "organization_spend_limit_exceeded", "organization_usage_limit_exceeded":
		return "spend_cap"
	case "credit_balance_exhausted", "workspace_member_credits_depleted", "workspace_owner_credits_depleted":
		return "credits"
	case "usage_not_included":
		return "subscription"
	case "slow_down", "route_rate_limit_exceeded", "rate_limit_exceeded":
		return "rate_limit"
	}
	quota := code == "usage_limit_reached" || code == "insufficient_quota"
	if status == http.StatusTooManyRequests || quota {
		reached := h.Get("X-Codex-Rate-Limit-Reached-Type")
		switch reached {
		case "workspace_member_credits_depleted", "workspace_owner_credits_depleted":
			return "credits"
		case "workspace_member_usage_limit_reached", "workspace_owner_usage_limit_reached":
			return "spend_cap"
		}
		if quota || reached == "rate_limit_reached" {
			active := strings.TrimSpace(h.Get("X-Codex-Active-Limit"))
			if active != "" && !strings.EqualFold(active, "codex") {
				return "model"
			}
			if active != "" || reached == "rate_limit_reached" {
				return "subscription"
			}
		}
	}
	if quota {
		return "quota"
	}
	return ""
}
