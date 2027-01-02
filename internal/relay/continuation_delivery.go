package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
	"golang.org/x/net/http/httpguts"
)

func mergeTurnHeaders(dst, src http.Header) {
	for name, values := range src {
		switch strings.ToLower(name) {
		case "x-codex-turn-state", "x-codex-active-limit", "x-codex-rate-limit-reached-type",
			"x-codex-primary-used-percent", "x-codex-primary-window-minutes", "x-codex-primary-reset-at",
			"x-codex-secondary-used-percent", "x-codex-secondary-window-minutes", "x-codex-secondary-reset-at",
			"x-codex-credits-has-credits", "x-codex-credits-unlimited", "x-codex-credits-balance",
			"openai-model", "x-model", "x-request-id", "retry-after":
			if len(values) == 1 && len(values[0]) <= 8192 && httpguts.ValidHeaderFieldValue(values[0]) {
				dst.Set(name, values[0])
			}
		}
	}
}

func restoreParent(data []byte, parent string) []byte {
	if parent == "" || !bytes.Contains(data, []byte("previous_response_id")) && !bytes.Contains(data, []byte(`\u`)) {
		return data
	}
	var root, response map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil {
		return data
	}
	changed := false
	restore := func(m map[string]json.RawMessage) bool {
		var id string
		if json.Unmarshal(m["previous_response_id"], &id) != nil || id != parent {
			return false
		}
		m["previous_response_id"] = json.RawMessage("null")
		return true
	}
	if json.Unmarshal(root["response"], &response) == nil && restore(response) {
		root["response"], _ = json.Marshal(response)
		changed = true
	}
	if restore(root) || changed {
		out, _ := json.Marshal(root)
		return out
	}
	return data
}

func (q *attempt) bridgeError(w http.ResponseWriter, client context.Context, p *ws.Error) {
	if client.Err() != nil || q.phase == draining {
		q.ev.DeliveryOutcome = "disconnected"
		if !q.committed {
			q.ev.StatusCode = 499
		}
		return
	}
	q.ev.ErrorCode = p.Code
	if q.committed {
		panic(http.ErrAbortHandler)
	}
	q.ev.StatusCode = p.Status
	if err := p.WriteHTTP(w); err != nil {
		q.deliveryError(client, err)
	}
}

func (q *attempt) commitBridge(w http.ResponseWriter, status int, media string) bool {
	h := q.upstreamHeaders.Clone()
	h.Set("Content-Type", media)
	q.capture.Response(status, h, media == "text/event-stream")
	if q.prepareResponseHeaders(h) != nil {
		q.ev.DeliveryOutcome, q.ev.ErrorCode, q.ev.StatusCode = "transform_failed", "response_transform_failed", 502
		reject(w, problem(q.ev.ErrorCode))
		return false
	}
	for k, v := range h {
		w.Header()[k] = v
	}
	q.committed = true
	q.ev.StatusCode = status
	w.WriteHeader(status)
	return true
}

func (s *Service) deliverContinuation(w http.ResponseWriter, r *http.Request, q *attempt, ctx context.Context, cancel context.CancelFunc, stopClient func() bool, cfg *routing.Settings, writeErr error) {
	client := r.Context()
	if writeErr != nil {
		q.bridgeError(w, client, dispatchError(writeErr, ctx.Err() != nil))
		return
	}
	q.source = "websocket"
	q.phase = relaying
	q.upstreamHeaders = make(http.Header)
	mergeTurnHeaders(q.upstreamHeaders, q.bridge.Header)
	obs := q.provider.Observer("responses-ws", true)
	if q.capture != nil {
		obs.CaptureDiagnostics()
	}
	q.beginProof(ctx)
	var startDrain func() time.Time
	if s.CancelDrainTimeout > 0 && stopClient() {
		var stop func()
		startDrain, stop = s.drainClock(ctx, client, cancel, q)
		defer stop()
	}
	defer http.NewResponseController(w).SetWriteDeadline(time.Time{})
	defer func() { q.timing.DeliveryEnd = time.Now() }()
	var writer streamWriter
	var pres *upstream.Presentation
	var dst io.Writer
	deadline := q.timing.Dispatched.Add(q.candidate.Head)
	for {
		read, cancelRead := context.WithDeadline(ctx, deadline)
		data, err := q.bridge.Read(read)
		timedOut := read.Err() == context.DeadlineExceeded || isTimeout(err)
		cancelRead()
		if (client.Err() != nil || q.ev.DeliveryOutcome == "disconnected") && q.phase != draining {
			q.ev.DeliveryOutcome = "disconnected"
			if !q.committed {
				q.ev.StatusCode = 499
			}
			if startDrain == nil {
				return
			}
			q.drain.Started = startDrain()
			if q.drain.Started.IsZero() {
				return
			}
			q.phase = draining
			q.capture = nil
			q.bridge.Drain()
			defer s.stopDrain(ctx, q)
		}
		if err != nil {
			p := problem("upstream_unavailable")
			if timedOut {
				p = problem("response_header_timeout")
			}
			if q.committed {
				p.Code = "upstream_body_error"
				if timedOut {
					p.Code = "upstream_idle_timeout"
				}
			}
			q.bridgeError(w, client, p)
			return
		}
		if q.timing.FirstByte.IsZero() {
			q.timing.FirstByte = time.Now()
		}
		var event struct{ Type string }
		malformed := json.Unmarshal(data, &event) != nil || event.Type == ""
		if malformed || q.recorder.Raw(data) == "response_conflict" {
			q.proofFailure = "response_conflict"
			if malformed {
				q.proofFailure = "invalid_event"
			}
			q.bridgeError(w, client, failure(502, "invalid_upstream_websocket_message", "", gatewayErrors["invalid_upstream_websocket_message"]))
			return
		}
		q.stage = transport.Responded
		q.facts = obs.WebSocket(data)
		q.capture.WebSocketFrame(data)
		if q.phase == draining {
			q.timing.Observe(q.facts)
			q.drain.Bytes += len(data)
			q.drain.Events++
			if q.drain.Done(q.facts) {
				return
			}
			continue
		}
		if obs.IsMetadataControl(event.Type) || event.Type == "response.metadata" || event.Type == "responsesapi.websocket_timing" {
			mergeTurnHeaders(q.upstreamHeaders, frameHeaders(data))
			continue
		}
		q.timing.Observe(q.facts)
		if q.headersAt.IsZero() {
			q.headersAt = time.Now()
			q.candidate.Headers()
			q.ev.UpstreamStatusCode = 200
		}
		status, media := 200, "text/event-stream"
		if event.Type == "error" || q.facts.Terminal == "failed" {
			var rejection struct {
				Status     int
				StatusCode int `json:"status_code"`
				Error      json.RawMessage
			}
			_ = json.Unmarshal(data, &rejection)
			status = rejection.Status
			if status == 0 {
				status = rejection.StatusCode
			}
			if status < 400 || status > 599 {
				status = 502
			}
			mergeTurnHeaders(q.upstreamHeaders, frameHeaders(data))
			code := q.facts.FailureCode()
			if code == "previous_response_not_found" {
				q.bridge.Lost()
				if !q.committed {
					q.ev.UpstreamStatusCode = status
					q.bridgeError(w, client, failure(502, "upstream_continuation_lost", "", "The upstream no longer has the previous response."))
					return
				}
			} else if code != "websocket_connection_limit_reached" {
				s.observeFailure(ctx, q, status, code, q.upstreamHeaders)
			}
			if event.Type == "error" && !q.committed {
				q.ev.UpstreamStatusCode = status
				if len(rejection.Error) > 0 {
					data, _ = json.Marshal(map[string]json.RawMessage{"error": rejection.Error})
				}
				media = "application/json"
			}
		}
		sse := media == "text/event-stream"
		data = restoreParent(data, q.bridge.Parent)
		if sse {
			status = 200
			data, err = upstream.SSEFrame(event.Type, data)
			if err != nil {
				q.bridgeError(w, client, failure(502, "invalid_upstream_websocket_message", "", gatewayErrors["invalid_upstream_websocket_message"]))
				return
			}
		}
		if !q.committed {
			if !q.commitBridge(w, status, media) {
				return
			}
			writer = q.streamWriter(w, client, sse)
			dst = writer
			pres = q.responsePresentation(ctx, writer, sse, media)
			if pres != nil {
				defer pres.Close()
				dst = pres
			}
		}
		if _, err := dst.Write(data); err != nil {
			q.deliveryError(client, err)
			if startDrain != nil && q.ev.DeliveryOutcome == "disconnected" && !q.drain.Done(q.facts) {
				startDrain()
				continue
			}
			return
		}
		if q.facts.Terminal != "" || event.Type == "error" {
			if err := writer.finish(pres); err != nil {
				q.deliveryError(client, err)
				return
			}
			q.ev.DeliveryOutcome = "delivered"
			if sse {
				q.executionFeedback(cfg, true)
			}
			q.publishProof(client, pres)
			return
		}
		deadline = time.Now().Add(q.candidate.Idle)
	}
}
