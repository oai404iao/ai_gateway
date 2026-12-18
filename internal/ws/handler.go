package ws

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/connector"
)

type Route struct{ ID, Model string }

type Config struct {
	Authenticate                     func(r *http.Request, upgrade bool) (string, error)
	Prepare                          func(context.Context, *http.Request, []byte, Route) (Attempt, error)
	MaxIdle                          int
	IdleTimeout, MaxAge, DialTimeout time.Duration
	MaxMessageBytes                  int64
}

// Upstream permits one reader concurrently with a writer. Close must unblock both.
type Upstream interface {
	Read(context.Context) ([]byte, *connector.SocketObservation, error)
	Write(context.Context, []byte) error
	Close() error
}

type Attempt struct {
	Dial          func(context.Context) (Upstream, error)
	Begin         func(context.Context, Upstream) error
	Route         Route
	URL, Identity string
	Header        http.Header
	Body          []byte
	Client        *http.Client
	StreamTimeout time.Duration
	Observe       func([]byte)
	Transform     func([]byte) ([]byte, error)
	Retry         func(error) (Attempt, bool)
	Finish        func(Result)
}

type Result struct {
	Outcome, Code string
	Status        int
	Terminal      []byte
	Observation   *connector.SocketObservation
	Uncertain     bool
	setupErr      error
}

type Error struct {
	Status               int
	Code, Message, Param string
	RetryAfter           int
}

func (e *Error) Error() string { return e.Message }

func publicError(err error) *Error {
	var e *Error
	if errors.As(err, &e) && e.Status >= 400 && e.Status < 600 {
		return e
	}
	return &Error{Status: 500, Code: "gateway_error", Message: "Request failed."}
}

func (e *Error) detail() map[string]any {
	kind := "invalid_request_error"
	switch {
	case e.Status >= 500:
		kind = "api_error"
	case e.Status == 401:
		kind = "authentication_error"
	case e.Status == 403:
		kind = "permission_error"
	case e.Code == "insufficient_quota":
		kind = "insufficient_quota"
	case e.Status == 429:
		kind = "rate_limit_error"
	}
	d := map[string]any{"type": kind, "code": e.Code, "message": e.Message}
	if e.Param != "" {
		d["param"] = e.Param
	}
	return d
}

func (e *Error) Body() map[string]any {
	d := e.detail()
	if e.Param == "" {
		d["param"] = nil
	}
	return map[string]any{"error": d}
}

func (e *Error) WriteHTTP(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	if e.Status == 401 {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(e.Body())
}

func (e *Error) payload() map[string]any {
	event := map[string]any{"type": "error", "status": e.Status, "error": e.detail()}
	if e.Code != "previous_response_not_found" {
		headers := map[string]int{}
		if e.RetryAfter > 0 {
			headers["retry-after"] = e.RetryAfter
		}
		event["headers"] = headers
	}
	return event
}

var errBinary = errors.New("expected text message")

type frame struct {
	data []byte
	obs  *connector.SocketObservation
	err  error
}

type peer struct {
	conn   Upstream
	frames chan frame
	cancel context.CancelFunc
}

type socket struct{ *websocket.Conn }

func (s socket) Read(ctx context.Context) ([]byte, *connector.SocketObservation, error) {
	kind, b, err := s.Conn.Read(ctx)
	if err == nil && kind != websocket.MessageText {
		return nil, nil, errBinary
	}
	return b, nil, err
}

func (s socket) Write(ctx context.Context, b []byte) error {
	return s.Conn.Write(ctx, websocket.MessageText, b)
}

func (s socket) Close() error { return s.CloseNow() }

func readPeer(parent context.Context, c Upstream, limit int64, onDisconnect context.CancelFunc) *peer {
	ctx, cancel := context.WithCancel(parent)
	p := &peer{c, make(chan frame), cancel}
	go func() {
		defer close(p.frames)
		for {
			b, obs, err := c.Read(ctx)
			if err != nil && !errors.Is(err, errBinary) && onDisconnect != nil {
				onDisconnect()
			}
			if err == nil && (int64(len(b)) > limit || !utf8.Valid(b)) {
				err = errors.New("invalid websocket message")
			}
			select {
			case p.frames <- frame{b, obs, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *peer) close() { p.cancel(); p.conn.Close() }

func (p *peer) write(ctx context.Context, b []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return p.conn.Write(ctx, b)
}

func (p *peer) send(ctx context.Context, v any) bool {
	b, err := json.Marshal(v)
	return err == nil && p.write(ctx, b) == nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.ctx.Err() != nil {
		(&Error{Status: 503, Code: "server_shutting_down", Message: "The gateway is shutting down and cannot accept a new WebSocket."}).WriteHTTP(w)
		return
	}
	key, err := h.config.Authenticate(r, true)
	if err != nil {
		publicError(err).WriteHTTP(w)
		return
	}
	h.mu.Lock()
	maxBytes := h.config.MaxMessageBytes
	h.mu.Unlock()
	w.Header().Set("X-Codex-Websocket-Max-Message-Bytes", strconv.FormatInt(maxBytes, 10))
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	h.mu.Lock()
	h.stats.Sessions++
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.stats.Sessions--; h.mu.Unlock() }()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel)
	defer stop()
	conn.SetReadLimit(maxBytes)
	downstream := readPeer(ctx, socket{conn}, maxBytes, cancel)
	defer downstream.close()
	s := session{h, ctx, r, key, owner(key, r), downstream, nil, ""}
	for ctx.Err() == nil {
		data := s.next
		s.next = nil
		if data == nil {
			f, ok := <-downstream.frames
			if errors.Is(f.err, errBinary) {
				downstream.send(ctx, (&Error{Status: 400, Code: "invalid_websocket_message", Message: "Responses WebSocket requests must be JSON text messages."}).payload())
				conn.Close(websocket.StatusUnsupportedData, "text frames required")
				return
			}
			if !ok || f.err != nil {
				return
			}
			data = f.data
		}
		if !s.handle(data) {
			return
		}
	}
}

type session struct {
	*Handler
	ctx           context.Context
	req           *http.Request
	key           string
	owner         [32]byte
	client        *peer
	next          []byte
	justCompleted string
}

type request struct {
	Type       string `json:"type"`
	Model      string `json:"model"`
	Previous   string `json:"previous_response_id"`
	ResponseID string `json:"response_id"`
}

func (s *session) handle(data []byte) bool {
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
	key, err := s.config.Authenticate(s.req, false)
	if err != nil || key != s.key {
		if err == nil || publicError(err).Status == 401 {
			err = &Error{Status: 401, Code: "invalid_api_key", Message: "Invalid or expired API key."}
		}
		s.client.send(s.ctx, publicError(err).payload())
		return false
	}
	var u *upstream
	var preferred Route
	if input.Previous != "" {
		u = s.resume(s.ctx, s.owner, input.Previous)
		if u != nil {
			preferred = u.key.route
		}
	}
	defer func() {
		if u != nil {
			s.discard(u)
		}
	}()
	a, err := s.config.Prepare(s.ctx, s.req, data, preferred)
	if err != nil {
		e := publicError(err)
		return s.client.send(s.ctx, e.payload()) && e.Code == "previous_response_not_found"
	}
	result := Result{Outcome: "failed", Code: "upstream_error", Status: 502}
	complete := a.Finish
	finish := sync.OnceFunc(func() {
		if complete != nil {
			complete(result)
		}
	})
	defer finish()
	reject := func(e Error) bool {
		if s.ctx.Err() != nil {
			result.Outcome = "cancelled"
			result.Code = "client_cancelled"
			result.Status = 499
			return false
		}
		result.Code = e.Code
		result.Status = e.Status
		return s.client.send(s.ctx, e.payload())
	}
	handshakeFailure := func(err error) bool {
		reject(Error{Status: 426, Code: "websocket_unavailable", Message: "No available upstream WebSocket route. Use POST /v1/responses over HTTP instead."})
		if result.Status == 426 && err == connector.ErrHandshake {
			result.Code = "upstream_websocket_handshake_failed"
		}
		return false
	}
	retry := func(reason error) bool {
		if input.Previous != "" || s.ctx.Err() != nil || a.Retry == nil || reason != connector.ErrUnavailable && reason != connector.ErrConnect {
			return false
		}
		next, ok := a.Retry(reason)
		if ok {
			a = next
			result.setupErr = nil
		}
		return ok
	}
	for {
		if a.Body == nil {
			a.Body = data
		}
		var out request
		if json.Unmarshal(a.Body, &out) != nil || out.Type != "response.create" || out.Model == "" {
			return reject(Error{Status: 400, Code: "invalid_request", Message: "Invalid upstream request."})
		}
		k := poolKey{s.owner, fingerprint(a.Dial != nil, a.Identity, a.URL, a.Header, input.Model, out.Model), a.Route}
		if out.Previous != input.Previous || (input.Previous != "" && (u == nil || u.key != k || !s.valid(u, input.Previous))) {
			return reject(Error{Status: 404, Code: "previous_response_not_found", Message: "Previous response was not found. Retrying the full request."})
		}
		if u == nil {
			u = s.take(func(x *upstream) bool { return x.key == k })
		}
		if u == nil {
			u, err = s.dial(s.ctx, a, k)
			if err != nil {
				if retry(err) {
					continue
				}
				return handshakeFailure(err)
			}
		}
		if u.requestLimit > 0 && int64(len(a.Body)) > u.requestLimit {
			result.Code = "websocket_message_too_large"
			result.Status = 413
			s.closeTooLarge()
			return false
		}
		if s.ctx.Err() != nil {
			result.Outcome = "cancelled"
			result.Code = "client_cancelled"
			return false
		}
		if a.Begin != nil {
			ctx, cancel := context.WithTimeout(s.ctx, s.config.DialTimeout)
			err := a.Begin(ctx, u.conn)
			cancel()
			if err != nil {
				return reject(Error{Status: 502, Code: "upstream_error", Message: "Upstream initialization failed."})
			}
		}
		if err := u.write(s.ctx, a.Body); err != nil {
			result.Uncertain = uncertain(err)
			return reject(Error{Status: 502, Code: "upstream_error", Message: "Upstream write failed."})
		}
		reuse, keep := s.relay(u, a, &result, finish)
		if result.setupErr != nil {
			setupErr := result.setupErr
			s.discard(u)
			u = nil
			if retry(setupErr) {
				continue
			}
			return handshakeFailure(setupErr)
		}
		if reuse {
			s.release(u)
			u = nil
		}
		return keep
	}
}

func (s *session) closeTooLarge() {
	s.client.conn.(socket).Conn.Close(websocket.StatusMessageTooBig, "request too large")
}
