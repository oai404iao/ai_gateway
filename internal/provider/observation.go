package provider

import (
	"net/http"

	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func ResponseObserver(p Provider, operation string, sse bool, status int, request []byte) upstream.Observation {
	o := p.Observer(operation, sse)
	if operation == "chat_completion" {
		o.SetChatRequest(request)
	}
	o.SetStatus(status)
	return o
}

type FundingObservation struct{ Source, CreditsCost, CreditsUnit string }

type FundingObserver interface {
	ObserveFunding(http.Header, upstream.Facts) FundingObservation
}

func ObserveFunding(p Provider, h http.Header, f upstream.Facts) FundingObservation {
	if observer, ok := p.(FundingObserver); ok {
		return observer.ObserveFunding(h, f)
	}
	return FundingObservation{}
}

type ErrorClassifier interface {
	ClassifyError(int, string, http.Header) string
}

func ClassifyError(p Provider, status int, code string, headers ...http.Header) string {
	if classifier, ok := p.(ErrorClassifier); ok {
		var h http.Header
		if len(headers) > 0 {
			h = headers[0]
		}
		if kind := classifier.ClassifyError(status, code, h); kind != "" {
			return kind
		}
	}
	switch code {
	case "invalid_api_key", "invalid_token", "token_expired", "authentication_error", "UNAUTHENTICATED":
		return "auth"
	case "insufficient_quota", "usage_limit_reached":
		return "quota"
	case "rate_limit_exceeded", "rate_limit_error", "RESOURCE_EXHAUSTED":
		return "rate_limit"
	}
	switch status {
	case http.StatusUnauthorized:
		return "auth"
	case http.StatusTooManyRequests:
		return "rate_limit"
	}
	return ""
}
