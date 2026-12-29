package ws

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type seedKey struct{}

func SessionSeed(ctx context.Context) *[32]byte { v, _ := ctx.Value(seedKey{}).(*[32]byte); return v }

type session struct {
	seed [32]byte
	*Handler
	ctx           context.Context
	req           *http.Request
	key           string
	owner         [32]byte
	client        *peer
	next          *frame
	justCompleted string
}

type request struct {
	Type       string `json:"type"`
	Model      string `json:"model"`
	Previous   string `json:"previous_response_id"`
	ResponseID string `json:"response_id"`
}

func (s *session) handle(f frame) bool {
	defer f.release()
	data := f.data
	var input request
	last := s.justCompleted
	s.justCompleted = ""
	parseErr := json.Unmarshal(data, &input)
	if parseErr == nil && input.Type == "response.interrupt" && last != "" && input.ResponseID == last {
		return s.client.send(s.ctx, map[string]string{"type": "response.interrupt.failed", "response_id": last})
	}
	if parseErr != nil || input.Type != "response.create" || len(input.Previous) > 1024 || strings.IndexFunc(input.Previous, unicode.IsControl) >= 0 {
		e := Error{Status: 400, Code: "invalid_request", Param: "body", Message: "WebSocket message must be a response.create JSON object."}
		if parseErr == nil && input.Type != "response.create" {
			e.Param = "type"
			e.Message = "WebSocket message type must be response.create."
		}
		s.client.send(s.ctx, e.payload())
		return false
	}
	if s.stopping() {
		s.client.send(s.ctx, ShuttingDown().payload())
		return false
	}
	key, err := s.config.Authenticate(s.req, false)
	if err != nil || key != s.key {
		if err == nil || publicError(err).Status == 401 {
			err = &Error{Status: 401, Code: "invalid_api_key", Message: "Invalid or expired API key."}
		}
		s.client.send(s.ctx, publicError(err).payload())
		return false
	}
	var previous *claim
	if input.Previous != "" {
		previous = s.waitHandoff(s.ctx, s.owner, input.Previous)
		if s.ctx.Err() != nil || s.Handler.ctx.Err() != nil {
			return false
		}
	}
	if s.stopping() {
		s.client.send(s.ctx, ShuttingDown().payload())
		return false
	}
	seed := s.seed
	ctx := context.WithValue(s.ctx, seedKey{}, &seed)
	prepare, err := s.config.Admit(s.req.WithContext(ctx), s.key, data)
	if err != nil {
		s.client.send(s.ctx, publicError(err).payload())
		return false
	}
	var u *upstream
	var preferred Route
	if input.Previous != "" {
		u = s.resume(previous)
		if u != nil {
			preferred = u.key.route
			seed = u.seed
		}
	}
	defer func() {
		if u != nil {
			s.discard(u)
		}
	}()
	restoreOnDenial := func(e *Error) {
		if e.PreserveContinuation && u != nil && previous != nil && s.restore(u, previous) {
			u = nil
		}
	}
	a, err := prepare(preferred)
	if err != nil {
		e := publicError(err)
		restoreOnDenial(e)
		sent := s.client.send(s.ctx, e.payload())
		if a.Finish != nil {
			result := Result{Dispatch: transport.NotSent, Status: e.Status, Code: e.Code, DeliveryOutcome: "delivered"}
			if !sent {
				result.DeliveryOutcome = "write_failed"
			}
			a.Finish(result)
		}
		return sent && e.Code == "previous_response_not_found"
	}
	result := Result{Dispatch: transport.NotSent, DeliveryOutcome: "not_committed", Code: "upstream_error", Status: 502}
	complete := a.Finish
	finish := sync.OnceFunc(func() {
		if complete != nil {
			complete(result)
		}
		f.release()
	})
	defer finish()
	reject := func(e Error) bool {
		if s.ctx.Err() != nil {
			result.disconnect()
			return false
		}
		result.Code = e.Code
		result.Status = e.Status
		sent := s.client.send(s.ctx, e.payload())
		if result.Dispatch == transport.NotSent && a.Permit != nil && e.Status != 502 && e.Status != 426 {
			result.DeliveryOutcome = "delivered"
			if !sent {
				result.DeliveryOutcome = "write_failed"
			}
		}
		return sent
	}
	var retryDenial *Error
	handshakeFailure := func(err error) bool {
		if retryDenial != nil {
			return reject(*retryDenial)
		}
		reject(Error{Status: 426, Code: "websocket_unavailable", Message: "No available upstream WebSocket route. Use POST /v1/responses over HTTP instead."})
		if result.Status == 426 && err == errHandshake {
			result.Code = "upstream_websocket_handshake_failed"
		}
		return false
	}
	retry := func(reason error) bool {
		if input.Previous != "" || s.ctx.Err() != nil || a.Retry == nil || reason != ErrConnect && reason != ErrNotSent && !errors.Is(reason, provider.ErrUnavailable) {
			return false
		}
		next, denial := a.Retry(reason)
		retryDenial = denial
		if next == nil {
			return false
		}
		a = *next
		return true
	}
	missing := Error{Status: 404, Code: "previous_response_not_found", Message: "Previous response was not found. Retrying the full request."}
	for {
		if s.stopping() {
			return reject(*ShuttingDown())
		}
		if a.Body == nil {
			a.Body = data
		}
		var out request
		if json.Unmarshal(a.Body, &out) != nil || out.Type != "response.create" || out.Model == "" {
			return reject(Error{Status: 400, Code: "invalid_request", Message: "Invalid upstream request."})
		}
		k := poolKey{s.owner, fingerprint(a.Identity, a.URL, a.Header, input.Model, out.Model), a.Route, a.Session}
		if out.Previous != input.Previous || (input.Previous != "" && (u == nil || u.key != k || !s.valid(u, previous))) {
			return reject(missing)
		}
		if !a.ValidUntil.IsZero() && !time.Now().Before(a.ValidUntil) {
			if input.Previous != "" {
				return reject(missing)
			}
			if retry(provider.ErrUnavailable) {
				continue
			}
			return handshakeFailure(provider.ErrUnavailable)
		}
		if u == nil && !a.FreshConnection {
			u = s.take(func(x *upstream) bool { return x.key == k })
		}
		if u == nil {
			u, err = s.dial(s.ctx, a, k)
			var denied *Error
			if errors.As(err, &denied) {
				return reject(*denied)
			}
			if a.DialResult != nil {
				if denied := a.DialResult(err); denied != nil {
					return reject(*denied)
				}
			}
			if err != nil {
				if retry(err) {
					continue
				}
				return handshakeFailure(err)
			}
		}
		u.seed = seed
		if u.requestLimit > 0 && int64(len(a.Body)) > u.requestLimit {
			result.Code = "websocket_message_too_large"
			result.Status = 413
			s.closeTooLarge()
			return false
		}
		if s.ctx.Err() != nil {
			result.disconnect()
			return false
		}
		if !a.ValidUntil.IsZero() && !time.Now().Before(a.ValidUntil) {
			if input.Previous != "" {
				return reject(missing)
			}
			if retry(provider.ErrUnavailable) {
				s.discard(u)
				u = nil
				continue
			}
			return handshakeFailure(provider.ErrUnavailable)
		}
		if a.Permit != nil {
			if denied := a.Permit(s.ctx); denied != nil {
				restoreOnDenial(denied)
				return reject(*denied)
			}
		}
		if s.ctx.Err() != nil {
			result.disconnect()
			return false
		}
		if input.Previous != "" && !s.valid(u, previous) {
			return reject(missing)
		}
		if a.OnDispatch != nil {
			a.OnDispatch()
		}
		result.Dispatch = transport.Uncertain
		result.Timing.Dispatched = time.Now()
		if err := u.write(s.ctx, a.Body); err != nil {
			return reject(Error{Status: 502, Code: "upstream_error", Message: "Upstream write failed."})
		}
		reuse, keep := s.relay(u, a, &result, finish)
		if !reuse {
			s.discard(u)
			u = nil
		}
		finish()
		if reuse {
			s.release(u)
			u = nil
		}
		return keep
	}
}

func (s *session) closeTooLarge() {
	s.client.conn.Close(websocket.StatusMessageTooBig, "request too large")
}
