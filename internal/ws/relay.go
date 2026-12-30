package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/transport"
	observation "github.com/oai404iao/ai_gateway/internal/upstream"
)

type event struct {
	Type       string `json:"type"`
	ResponseID string `json:"response_id"`
	Status     int    `json:"status"`
	StatusCode int    `json:"status_code"`
	Error      struct {
		Code string `json:"code"`
	} `json:"error"`
	Response struct {
		ID string `json:"id"`
	} `json:"response"`
}

func (e event) ack() bool {
	return e.Type == "response.interrupt.accepted" || e.Type == "response.interrupt.failed"
}

func (e event) metadata() bool {
	return e.Type == "response.metadata" || e.Type == "responsesapi.websocket_timing"
}

func (e event) id() string {
	if e.ack() || e.metadata() {
		return e.ResponseID
	}
	switch e.Type {
	case "response.created", "response.completed", "response.failed", "response.incomplete":
		return e.Response.ID
	}
	if e.Response.ID != "" {
		return e.Response.ID
	}
	return e.ResponseID
}

type signal struct {
	id, code                          string
	status                            int
	ack, metadata, created, stateLost bool
}

func (a Attempt) classify(e event) signal {
	out := signal{id: e.id(), ack: e.ack(), metadata: e.metadata(), created: e.Type == "response.created", code: e.Error.Code, status: e.Status}
	if out.status == 0 {
		out.status = e.StatusCode
	}
	if a.Observer != nil {
		out.metadata = out.metadata || a.Observer.IsMetadataControl(e.Type)
	}
	if e.Type == "error" {
		out.stateLost = out.code == "websocket_connection_limit_reached" || out.code == "previous_response_not_found"
	}
	return out
}

type interruptState int

const (
	none interruptState = iota
	pending
	answered
	rejected
)

func (r *Result) disconnect() {
	r.DeliveryOutcome, r.Code, r.Status = "disconnected", "client_disconnected", 499
}

func (r *Result) writeFailure(ctx context.Context, err error) {
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		r.DeliveryOutcome, r.Code, r.Status = "write_failed", "downstream_write_timeout", 504
	case ctx.Err() != nil || websocket.CloseStatus(err) != -1 || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET):
		r.disconnect()
	default:
		r.DeliveryOutcome, r.Code, r.Status = "write_failed", "downstream_write_failed", 502
	}
}

func (s *session) relay(u *upstream, a Attempt, result *Result, finish func()) (reuse, keep bool) {
	defer func() {
		if result.Timing.DeliveryEnd.IsZero() {
			result.Timing.DeliveryEnd = time.Now()
		}
	}()
	if a.Observer == nil {
		a.Observer = observation.NewObserver("responses-ws", true)
	}
	timeout := a.StreamTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	idle := time.NewTimer(timeout)
	defer idle.Stop()
	var created string

	interrupt := none
	var ackDeadline time.Time
	waitAck := func() {
		ackDeadline = time.Now().Add(min(timeout, 2*time.Second))
		idle.Reset(time.Until(ackDeadline))
	}
	clientDone, clientFrames := s.ctx.Done(), s.client.frames
	d := &result.Drain
	var deadline <-chan time.Time
	var limit time.Time
	var timer *time.Timer
	reason := "upstream_closed"
	awaitingInterrupt := false
	drainFacts := func() observation.Facts {
		f := result.Facts
		if awaitingInterrupt {
			// Final usage alone cannot confirm an interrupted turn.
			f.UsageState = ""
		}
		return f
	}
	defer func() {
		if timer != nil {
			timer.Stop()
			if reason == "upstream_closed" && s.Handler.ctx.Err() != nil {
				reason = "shutdown"
			}
			d.Stop(drainFacts(), reason)
			result.disconnect()
		}
		if awaitingInterrupt {
			result.Facts.Terminal = "failed"
		}
		if s.Handler.ctx.Err() != nil && timer == nil && (awaitingInterrupt || result.Facts.Terminal == "") {
			result.disconnect()
		}
	}()
	disconnect := func() bool {
		result.disconnect()
		if result.Dispatch != transport.Responded || s.config.CancelDrainTimeout <= 0 || s.Handler.ctx.Err() != nil || d.Done(drainFacts()) {
			return false
		}
		d.Started = time.Now()
		limit = d.Started.Add(s.config.CancelDrainTimeout)
		if hard, ok := s.ctx.Deadline(); ok && hard.Before(limit) {
			limit = hard
		}
		if !limit.After(d.Started) {
			return false
		}
		u.reader.draining.Store(true)
		timer = time.NewTimer(time.Until(limit))
		deadline = timer.C
		clientDone, clientFrames = nil, nil
		if a.OnDrain != nil {
			a.OnDrain()
		}
		return true
	}
	for {
		select {
		case <-s.Handler.ctx.Done():
			reason = "shutdown"
			result.disconnect()
			return false, false
		case <-deadline:
			reason = "timeout"
			if hard, ok := s.ctx.Deadline(); ok && !limit.Before(hard) {
				reason = "request_deadline"
			}
			return false, false
		case <-clientDone:
			if !disconnect() {
				return false, false
			}
		case <-idle.C:
			if !ackDeadline.IsZero() {
				reason = "timeout"
				return false, s.next != nil
			}
			reason = "idle"
			result.Code = "upstream_idle_timeout"
			result.Status = 504
			return false, false
		case f, ok := <-clientFrames:
			// Defer the refusal, but keep listening for interrupts and EOF.
			if f.busy != nil {
				s.next = &f
				continue
			}
			if !ok || f.err != nil {
				if !disconnect() {
					return false, false
				}
				continue
			}
			var msg struct {
				request
				Mode json.RawMessage `json:"mode"`
			}
			parsed := json.Unmarshal(f.data, &msg) == nil
			if parsed && msg.Type == "response.create" && s.stopping() {
				f.release()
				if !s.client.send(s.ctx, ShuttingDown().payload()) && !disconnect() {
					return false, false
				}
				continue
			}
			if !ackDeadline.IsZero() && s.next == nil {
				s.next = &f
				if result.Facts.Terminal == "completed" && parsed && msg.Type == "response.create" {
					clientFrames = nil
					continue
				}
				return false, true
			}
			if !parsed || interrupt != none || msg.Type != "response.interrupt" || created == "" || msg.ResponseID != created {
				f.release()
				result.Code = "invalid_interrupt_event"
				return false, false
			}
			if a.FilterClientMetadata {
				control := struct {
					Type       string `json:"type"`
					ResponseID string `json:"response_id"`
					Mode       string `json:"mode,omitempty"`
				}{Type: msg.Type, ResponseID: created}
				var mode string
				if json.Unmarshal(msg.Mode, &mode) == nil && mode == "discard_partial_items" {
					control.Mode = mode
				}
				f.data, _ = json.Marshal(control)
			}
			// Cancelling a coder/websocket write closes the reader too, even
			// when the interrupt has already reached the upstream.
			ctx, cancel := context.WithCancel(s.Handler.ctx)
			written := make(chan error, 1)
			go func() {
				err := u.write(ctx, f.data)
				f.release()
				written <- err
			}()
			var err error
			select {
			case err = <-written:
			case <-clientDone:
				if !disconnect() {
					cancel()
					<-written
					return false, false
				}
				select {
				case err = <-written:
				case <-deadline:
					reason = "timeout"
					cancel()
					<-written
					return false, false
				}
			}
			cancel()
			if err != nil {
				reason = "interrupt_write_failed"
				if s.Handler.ctx.Err() != nil {
					reason = "shutdown"
				}
				result.Code = "response_interrupt_send_failed"
				return false, false
			}
			interrupt = pending
		case f, ok := <-u.frames:
			if result.Timing.FirstByte.IsZero() {
				result.Timing.FirstByte = f.firstByte
			}
			if !ok || f.err != nil {
				if errors.Is(f.err, errDrainLimit) {
					reason = "bytes"
				}
				if !ackDeadline.IsZero() {
					return false, false
				}
				result.Code = "upstream_incomplete"
				if timer == nil && websocket.CloseStatus(f.err) == websocket.StatusMessageTooBig {
					result.Status = 413
					result.Code = "websocket_message_too_large"
					s.closeTooLarge()
				}
				return false, false
			}
			if timer == nil && s.ctx.Err() != nil && !disconnect() {
				return false, false
			}
			if timer != nil {
				if s.Handler.ctx.Err() != nil {
					reason = "shutdown"
					return false, false
				}
				if !time.Now().Before(limit) {
					reason = "timeout"
					return false, false
				}
				if len(f.data) > observation.DrainBytes-d.Bytes {
					reason = "bytes"
					return false, false
				}
				d.Bytes += len(f.data)
				d.Events++
			}
			var e event
			err := json.Unmarshal(f.data, &e)
			v := a.classify(e)
			id := v.id
			if err != nil || e.Type == "" || len(id) > 1024 || strings.IndexFunc(id, unicode.IsControl) >= 0 {
				reason = "malformed"
				if ackDeadline.IsZero() {
					result.Code = "invalid_upstream_websocket_message"
				}
				return false, false
			}
			if !ackDeadline.IsZero() {
				if !time.Now().Before(ackDeadline) {
					reason = "timeout"
					return false, s.next != nil
				}
				if (!v.ack && !v.metadata) || (v.ack || id != "") && id != created {
					reason = "invalid_interrupt_event"
					return false, false
				}
				accepted := e.Type == "response.interrupt.accepted"
				interrupted := awaitingInterrupt
				if v.ack && interrupted {
					awaitingInterrupt = false
					result.Facts.Terminal = "failed"
					if accepted {
						result.Facts.Terminal = "interrupted"
						result.Code = ""
					}
				}
				if timer != nil {
					if v.ack || d.Done(drainFacts()) {
						return false, false
					}
					continue
				}
				ctx, cancel := context.WithDeadline(s.ctx, ackDeadline)
				err := s.client.write(ctx, stripAttribution(f.data))
				cancel()
				if err != nil {
					result.writeFailure(s.ctx, err)
					if !v.ack && result.DeliveryOutcome == "disconnected" && disconnect() {
						continue
					}
					return false, false
				}
				if v.ack {
					return accepted == interrupted, true
				}
				continue
			}
			result.Dispatch = transport.Responded
			idle.Reset(timeout)
			if v.created && interrupt == none {
				if created != "" && created != id {
					result.Code = "ambiguous_response_id"
					return false, false
				}
				created = id
			}
			facts := a.Observer.WebSocket(f.data)
			terminal := facts.Terminal != ""
			completion := terminal && (e.Type == "response.completed" || e.Type == "response.failed" || e.Type == "response.incomplete" || e.Type == "response.cancelled")
			if v.ack && (interrupt != pending || id != created) || interrupt != none && (completion || id != "") && id != created {
				result.Code = "invalid_interrupt_event"
				return false, false
			}
			if v.ack {
				interrupt = answered
				if e.Type == "response.interrupt.failed" {
					interrupt = rejected
				}
			}
			if e.Type == "response.incomplete" && (facts.Terminal == "interrupted" || facts.Terminal == "completed") {
				if (interrupt == pending || interrupt == answered) && id == created {
					facts.Terminal = "interrupted"
				} else {
					facts.Terminal = "failed"
				}
			}
			success := !v.stateLost && (facts.Terminal == "completed" || facts.Terminal == "interrupted")
			if success && created != "" && id != created {
				result.Code = "invalid_interrupt_event"
				return false, false
			}
			result.Facts = facts
			result.Timing.Observe(facts)
			if terminal {
				if timer == nil || !success {
					result.Terminal = f.data
				}
				if !success {
					if v.code != "" && len(v.code) <= 128 && strings.IndexFunc(v.code, unicode.IsControl) < 0 {
						result.Code = v.code
					}
					if v.status >= 400 && v.status < 600 {
						result.UpstreamStatus = v.status
						result.Status = v.status
					}
				} else {
					result.Status = 200
					result.UpstreamStatus = 200
					result.Code = ""
				}
			}

			awaitingInterrupt = interrupt == pending && facts.Terminal == "interrupted"
			if awaitingInterrupt {
				result.Facts.Terminal = ""
				result.Code = "invalid_interrupt_event"
				if timer != nil {
					waitAck()
				}
			}
			if timer != nil {
				if d.Done(drainFacts()) {
					return false, false
				}
				continue
			}
			if a.Observe != nil {
				a.Observe(f.data)
			}
			out := f.data
			if a.Transform != nil && !v.ack && !v.stateLost && e.Type != "error" {
				var err error
				out, err = a.Transform(bytes.Clone(f.data))
				var display event
				if err != nil || json.Unmarshal(out, &display) != nil || display.Type != e.Type || display.id() != e.id() {
					result.DeliveryOutcome = "transform_failed"
					result.Code = "response_transform_failed"
					result.Status = 502
					return false, false
				}
			}
			if success {
				s.claim(u, id)
			}
			result.Committed = true
			out = stripAttribution(out)
			if a.PostProcess != nil {
				out = a.PostProcess(out)
			}
			err = s.client.write(s.ctx, out)
			if awaitingInterrupt {
				waitAck()
			}
			if err != nil {
				result.writeFailure(s.ctx, err)
				if result.DeliveryOutcome == "disconnected" && disconnect() {
					continue
				}
				return false, false
			}
			if result.Timing.FirstWrite.IsZero() {
				result.Timing.FirstWrite = time.Now()
			}
			result.DeliveryOutcome = "delivered"
			if !terminal {
				continue
			}
			if !success {
				return false, true
			}
			if interrupt == pending {
				if facts.Terminal == "completed" {
					result.Timing.DeliveryEnd = time.Now()
					finish()
					tail := *result
					result = &tail
					waitAck()
				}
				continue
			}
			if interrupt == none && created != "" {
				s.justCompleted = id
			}
			return interrupt != answered || facts.Terminal == "interrupted", true
		}
	}
}

func stripAttribution(b []byte) []byte {
	if !bytes.Contains(b, []byte("attribution")) && !bytes.Contains(b, []byte("\\u")) {
		return b
	}
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&obj) != nil {
		return b
	}
	changed := false
	nested, _ := obj["response"].(map[string]any)
	for _, parent := range []map[string]any{obj, nested} {
		usage, _ := parent["usage"].(map[string]any)
		if _, ok := usage["attribution"]; ok {
			delete(usage, "attribution")
			changed = true
		}
	}
	if !changed {
		return b
	}
	out, _ := json.Marshal(obj)
	return out
}
