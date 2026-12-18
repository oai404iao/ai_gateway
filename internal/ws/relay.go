package ws

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/connector"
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
		ID      string `json:"id"`
		Details struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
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

func uncertain(err error) bool {
	return errors.Is(err, connector.ErrProtocol) || errors.Is(err, connector.ErrUncertain)
}

type signal struct {
	id, terminal, code                                       string
	status                                                   int
	ack, metadata, created, completion, cancelled, stateLost bool
}

func (f frame) classify(e event) signal {
	if f.obs != nil {
		v := f.obs.Event
		out := signal{
			created: v.Created, completion: v.Completion, cancelled: v.Cancelled,
			stateLost: v.StateError != "none", terminal: f.obs.Facts.Terminal, code: f.obs.Facts.ErrorCode,
		}
		if v.ResponseID != nil {
			out.id = *v.ResponseID
		}
		if v.Status != nil {
			out.status = *v.Status
		}
		if v.Control != nil {
			out.metadata = *v.Control == "metadata"
			out.ack = !out.metadata
		}
		if out.stateLost && out.code == "" {
			out.code = v.StateError
		}
		return out
	}
	out := signal{id: e.id(), ack: e.ack(), metadata: e.metadata(), created: e.Type == "response.created", code: e.Error.Code, status: e.Status}
	if out.status == 0 {
		out.status = e.StatusCode
	}
	switch e.Type {
	case "response.completed":
		out.terminal = "completed"
		out.completion = true
	case "response.incomplete":
		out.terminal = "failed"
		out.completion = true
		if e.Response.Details.Reason == "interrupted" {
			out.terminal = "interrupted"
		}
	case "response.failed":
		out.terminal = "failed"
		out.completion = true
	case "response.cancelled":
		out.terminal = "failed"
		out.cancelled = true
	case "error":
		out.terminal = "failed"
	}
	return out
}

type interruptState int

const (
	none interruptState = iota
	pending
	answered
)

func (s *session) relay(u *upstream, a Attempt, result *Result, finish func()) (reuse, keep bool) {
	timeout := a.StreamTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	idle := time.NewTimer(timeout)
	defer idle.Stop()
	var created string
	var committed bool
	interrupt := none
	for {
		select {
		case <-s.ctx.Done():
			result.Outcome = "cancelled"
			result.Code = "client_cancelled"
			return false, false
		case <-idle.C:
			result.Code = "stream_idle_timeout"
			result.Status = 504
			return false, false
		case f, ok := <-s.client.frames:
			if !ok || f.err != nil {
				result.Outcome = "cancelled"
				result.Code = "client_cancelled"
				return false, false
			}
			var msg request
			if json.Unmarshal(f.data, &msg) != nil || interrupt != none || msg.Type != "response.interrupt" || created == "" || msg.ResponseID != created {
				result.Code = "invalid_interrupt_event"
				return false, false
			}
			if err := u.write(s.ctx, f.data); err != nil {
				result.Uncertain = uncertain(err)
				result.Code = "response_interrupt_send_failed"
				return false, false
			}
			interrupt = pending
		case f, ok := <-u.frames:
			if !ok || f.err != nil {
				if !committed && (f.err == connector.ErrUnavailable || f.err == connector.ErrConnect || f.err == connector.ErrHandshake) {
					result.setupErr = f.err
				}
				result.Uncertain = uncertain(f.err)
				if websocket.CloseStatus(f.err) == websocket.StatusMessageTooBig {
					result.Status = 413
					result.Code = "websocket_message_too_large"
					s.closeTooLarge()
				}
				return false, false
			}
			var e event
			if json.Unmarshal(f.data, &e) != nil || e.Type == "" {
				result.Code = "invalid_upstream_websocket_message"
				return false, false
			}
			v := f.classify(e)
			id := v.id
			if len(id) > 1024 || strings.IndexFunc(id, unicode.IsControl) >= 0 {
				result.Code = "invalid_upstream_websocket_message"
				return false, false
			}
			if u.delayed[id] {
				if v.ack {
					delete(u.delayed, id)
					continue
				}
				if v.metadata {
					continue
				}
				result.Code = "ambiguous_response_id"
				return false, false
			}
			idle.Reset(timeout)
			if v.created && interrupt == none {
				if created != "" && created != id {
					result.Code = "ambiguous_response_id"
					return false, false
				}
				created = id
			}
			if v.ack && (interrupt != pending || id != created) || interrupt != none && (v.completion || v.cancelled || id != "") && id != created {
				result.Code = "invalid_interrupt_event"
				return false, false
			}
			if v.ack {
				interrupt = answered
			}
			terminal := v.terminal != ""
			success := !v.stateLost && (v.terminal == "completed" || v.terminal == "interrupted" && interrupt != none && id == created)
			if success && created != "" && id != created {
				result.Code = "invalid_interrupt_event"
				return false, false
			}
			committed = true
			result.Observation = f.obs
			if a.Observe != nil {
				a.Observe(f.data)
			}
			out := f.data
			if a.Transform != nil && !v.ack && !v.stateLost && (f.obs != nil || e.Type != "error") {
				var err error
				out, err = a.Transform(bytes.Clone(f.data))
				var display event
				if err != nil || json.Unmarshal(out, &display) != nil || display.Type != e.Type || display.id() != e.id() {
					result.Code = "response_transform_failed"
					return false, false
				}
			}
			if success {
				s.claim(u, id, interrupt != pending)
			}
			if s.client.write(s.ctx, stripAttribution(out)) != nil {
				result.Outcome = "cancelled"
				result.Code = "client_cancelled"
				return false, false
			}
			if !terminal {
				continue
			}
			result.Terminal = f.data
			if !success {
				if v.code != "" && len(v.code) <= 128 && strings.IndexFunc(v.code, unicode.IsControl) < 0 {
					result.Code = v.code
				}
				if v.status >= 400 && v.status < 600 {
					result.Status = v.status
				}
				return false, true
			}
			result.Outcome = "succeeded"
			result.Status = 200
			result.Code = ""

			if interrupt == pending {
				finish()
				return s.waitAck(u, id, timeout)
			}
			if interrupt == none && created != "" {
				s.justCompleted = id
			}
			return true, true
		}
	}
}

func (s *session) waitAck(u *upstream, id string, timeout time.Duration) (bool, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return false, false
		case f, ok := <-s.client.frames:
			if !ok || f.err != nil {
				return false, false
			}
			s.next = f.data
			if len(u.delayed) >= 32 {
				return false, true
			}
			u.delayed[id] = true
			return true, true
		case f, ok := <-u.frames:
			var e event
			if !ok || f.err != nil || json.Unmarshal(f.data, &e) != nil {
				return false, false
			}
			v := f.classify(e)
			if (!v.ack && !v.metadata) || (v.ack || v.id != "") && v.id != id {
				return false, false
			}
			if s.client.write(s.ctx, stripAttribution(f.data)) != nil {
				return false, false
			}
			if v.ack {
				return true, true
			}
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
