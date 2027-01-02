package relay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"slices"
	"syscall"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type replayBody struct {
	io.Reader
	io.Closer
}

type wireSample struct {
	src io.Reader
	raw bytes.Buffer
	eof bool
}

func (s *wireSample) Read(p []byte) (int, error) {
	n, err := s.src.Read(p)
	s.raw.Write(p[:n])
	s.eof = err == io.EOF
	return n, err
}

// Inspect a bounded error prefix before selecting a retry; replay the original wire bytes unchanged.
func (s *Service) observeHTTP(ctx context.Context, q *attempt, res *http.Response, cfg *routing.Settings) {
	const limit = 64 << 10
	c := q.candidate
	var sample []byte
	var sampleComplete bool
	if res.Body != nil {
		wire := &wireSample{src: res.Body}
		src, closeAll, err := provider.DecodeResponse(io.LimitReader(wire, limit), res.Header)
		if err == nil {
			sample, err = io.ReadAll(io.LimitReader(src, limit))
			sampleComplete = err == nil && wire.raw.Len() < limit && len(sample) < limit
		}
		closeAll()
		// The wire body may be complete even when the decoded sample hit its limit.
		wireComplete := sampleComplete || wire.eof || int64(wire.raw.Len()) == res.ContentLength
		if err == nil && wireComplete && q.ev.Operation != "responses-ws" {
			q.sampledResponse = &http.Response{StatusCode: res.StatusCode, Header: res.Header, Body: io.NopCloser(bytes.NewReader(wire.raw.Bytes()))}
		}
		res.Body = replayBody{io.MultiReader(&wire.raw, res.Body), res.Body}
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	obs := q.provider.Observer(q.ev.TargetOperation, media == "text/event-stream")
	obs.SetStatus(res.StatusCode)
	if q.capture != nil {
		obs.CaptureDiagnostics()
	}
	obs.Push(sample)
	facts := obs.Finish()
	if sampleComplete && q.ev.Operation != "responses-ws" {
		q.observedError = true
		q.facts = facts
		q.timing.Observe(facts)
		q.source = "json"
		if media == "text/event-stream" {
			q.source = "sse"
		}
	}
	if s.observeFailure(ctx, q, res.StatusCode, facts.FailureCode(), res.Header) {
		return
	}
	if serviceError(res.StatusCode) {
		c.ExecutionFailed(cfg)
	}
	if s.ReportFailure != nil && !facts.ModelError {
		var code string
		if sampleComplete {
			code = facts.DisableCode()
		}
		s.ReportFailure(c.Candidate.Disable, res.StatusCode, code)
	}
}
func (s *Service) observeFailure(ctx context.Context, q *attempt, status int, code string, h http.Header) bool {
	c := q.candidate
	if q.ev.Operation == "responses-ws" && (code == "previous_response_not_found" || code == "websocket_connection_limit_reached") {
		return false
	}
	q.resource, q.cooldownUntil = s.Runtime.ObserveRejection(provider.WithRegistry(ctx, q.route.Providers()), s.DB, s.SQLite, c.Candidate, c.Decision, q.provider, status, code, h)
	handled := q.resource != ""
	if v := q.session; v != nil && v.hit != nil && !v.hit.strict && v.hit.matches(c.Candidate) {
		switch code {
		case "previous_response_not_found", "connection_limit_reached", "websocket_connection_limit_reached", "invalid_request", "invalid_interrupt_event", "websocket_message_too_large":
		default:
			v.rejected = handled || serviceError(q.ev.UpstreamStatusCode)
		}
	}
	return handled
}

func serviceError(status int) bool {
	return slices.Contains([]int{500, 502, 503, 504}, status)
}

func disconnected(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()
}

func (q *attempt) executionFeedback(cfg *routing.Settings, live bool) {
	f := q.facts
	switch {
	case f.Terminal == "completed" || f.Terminal == "interrupted":
		q.candidate.Completed()
	case f.Terminal == "failed":
		status := q.ev.UpstreamStatusCode
		switch f.FailureCode() {
		case "previous_response_not_found", "websocket_connection_limit_reached", "invalid_request", "invalid_interrupt_event":
			return
		}
		if serviceError(status) || status < 400 && (f.InvalidProtocol || slices.Contains([]string{"server_error", "internal_server_error", "server_is_overloaded"}, f.FailureCode())) {
			q.candidate.ExecutionFailed(cfg)
		}
	case !live || q.ev.DeliveryOutcome == "disconnected" || q.ev.DeliveryOutcome == "write_failed" || q.ev.DeliveryOutcome == "transform_failed":
		return
	case f.Malformed || f.MissingTerminal || f.Terminal == "incomplete":
		q.candidate.ExecutionFailed(cfg)
	default:
		switch q.ev.ErrorCode {
		case "upstream_incomplete", "upstream_body_error", "upstream_idle_timeout", "invalid_upstream_websocket_message", "ambiguous_response_id", "upstream_content_encoding_unsupported":
			q.candidate.ExecutionFailed(cfg)
		}
	}
}
