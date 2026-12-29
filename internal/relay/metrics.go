package relay

import (
	"cmp"
	"net/http"
	"time"

	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func elapsed(start, end time.Time) *int {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return nil
	}
	ms := int(end.Sub(start).Milliseconds())
	return &ms
}

type timedWriter struct {
	http.ResponseWriter
	first *time.Time
}

func (w timedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w timedWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 && w.first.IsZero() {
		*w.first = time.Now()
	}
	return n, err
}

func (q *attempt) failedBeforeSend() bool {
	return q.stage == prepareFailed || q.stage == transport.NotSent && (q.ev.ErrorCode == "websocket_message_too_large" || q.ev.ErrorCode == "invalid_request")
}

func (q *attempt) failure() (string, string) {
	switch {
	case q.stopReason != "" && q.stage == transport.NotSent && q.checked != 0:
		return "prepare_failed", "request"
	case q.resource != "":
		return "resource_rejection", q.resource
	case q.candidate.FailureScope == "path":
		return "connection_failure", "path"
	case q.candidate.FailureScope == "execution":
		return "execution_failure", "execution"
	case q.ev.Outcome == "succeeded":
		return "", ""
	case q.ev.UpstreamStatusCode >= 400 || q.facts.Terminal == "failed":
		return "upstream_rejection", "request"
	case q.ev.DeliveryOutcome == "disconnected":
		return "cancelled", "request"
	case q.ev.DeliveryOutcome == "write_failed" || q.ev.DeliveryOutcome == "transform_failed":
		return "delivery_failure", "request"
	case q.unavailable:
		return "candidate_unavailable", "candidate"
	case q.failedBeforeSend():
		return "prepare_failed", "request"
	case q.ev.ErrorCode == "previous_response_not_found":
		return "candidate_unavailable", "candidate"
	default:
		return "transport_error", "request"
	}
}

func (q *attempt) retryDecision(retry bool) (string, string) {
	if retry {
		switch {
		case q.unavailable:
			return "reselect", ""
		case q.pathFailed:
			return "other_path", ""
		default:
			return "other_candidate", ""
		}
	}
	switch {
	case q.ev.Outcome == "succeeded":
		return "stop", "success"
	case q.drain.Reason != "":
		return "stop", "draining"
	case q.ev.DeliveryOutcome == "disconnected":
		return "stop", "cancelled"
	case q.ev.DeliveryOutcome == "write_failed" || q.ev.DeliveryOutcome == "transform_failed":
		return "stop", "delivery_failure"
	case q.stopReason != "" && q.stopReason != "response_started":
		return "stop", q.stopReason
	case q.in.Previous != "":
		return "stop", "continuation"
	case q.failedBeforeSend():
		return "stop", "prepare_failed"
	case q.ev.Operation == "responses-ws":
		if q.stage == transport.NotSent {
			return "stop", "ws_handshake"
		}
		return "stop", "ws_sent"
	case q.committed:
		return "stop", "committed"
	default:
		return "stop", "response_started"
	}
}

func (q *attempt) summarize(retry bool) {
	if q.summarized {
		return
	}
	q.summarized = true
	q.life.BindingFailure(q.stopReason)
	c := q.candidate
	state, reason := "uncertain", ""
	switch q.stage {
	case prepareFailed:
		state, reason = "not_sent", "prepare_failed"
	case transport.NotSent:
		state, reason = "not_sent", "not_sent"
		if q.pathFailed {
			reason = "connect_failed"
		}
	case transport.Responded:
		state, reason = "responded", "retryable_status"
	}
	code := "upstream_unavailable"
	if retry && q.stage == transport.Responded {
		code = "upstream_http_error"
	}
	if !retry {
		reason = ""
		code, _ = q.fallbackError()
		if q.ev.Outcome == "succeeded" {
			code = ""
		}
	}
	kind, scope := q.failure()
	decision, stop := q.retryDecision(retry)
	q.life.AddAttempt(diagnostics.AttemptSummary{
		CheckedGeneration: q.checked, Priority: c.Priority, Pick: c.PickReason, HalfOpen: c.HalfOpen, FailureKind: kind, FailureScope: scope,
		CooldownUntil: cmp.Or(q.cooldownUntil, c.CooldownUntil), Retry: decision, StopReason: stop,
		Number: q.number, ChannelID: c.ID, Provider: c.Provider, UpstreamModel: c.Model,
		Transport: cmp.Or(c.Transport, transport.Go), StartedAt: q.started.UTC(), DurationMS: int(time.Since(q.started).Milliseconds()),
		DispatchState: state, StatusCode: q.ev.UpstreamStatusCode, ErrorCode: code, RetryReason: reason,
	})
}

func (q *attempt) projectLifecycle() {
	l, t, start := &q.life, &q.timing, q.ev.StartedAt
	if q.stage == prepareFailed || q.stage == transport.NotSent {
		l.BindingFailure(q.ev.ErrorCode)
	}
	l.PrepareMS = elapsed(q.started, q.prepared)
	l.DispatchedMS = elapsed(start, t.Dispatched)
	l.UpstreamHeadersMS = elapsed(start, q.headersAt)
	l.TTFBMS = elapsed(t.Dispatched, t.FirstByte)
	l.TTFEMS = elapsed(start, t.FirstEvent)
	l.TTFTMS = elapsed(start, t.FirstOutput)
	q.ev.TTFTMS = l.TTFTMS
	l.UpstreamTerminalMS = elapsed(start, t.Terminal)
	l.GenerationMS = elapsed(t.FirstOutput, t.Terminal)
	if q.drain.Reason != "" {
		t.DeliveryEnd = q.drain.Started
		l.DrainReason = q.drain.Reason
		ms := int(q.drain.Duration.Milliseconds())
		l.DrainMS = &ms
		q.capture = nil
	}
	l.FirstWriteMS = elapsed(start, t.FirstWrite)
	l.DeliveryEndMS = elapsed(start, t.DeliveryEnd)
	l.DeliveryMS = elapsed(t.FirstWrite, t.DeliveryEnd)
	if q.facts.UsageState != "" && q.facts.UsageState != "missing" {
		l.UsageSource = q.source
	}
}
