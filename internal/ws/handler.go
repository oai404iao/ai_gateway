package ws

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/connector"
)

type Config struct {
	Authenticate                     func(*http.Request) (string, error)
	Prepare                          func(context.Context, *http.Request, []byte, string) (Attempt, error)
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
	Dial                   func(context.Context) (Upstream, error)
	Begin                  func(context.Context, Upstream) error
	RouteID, URL, Identity string
	Header                 http.Header
	Body                   []byte
	Client                 *http.Client
	StreamTimeout          time.Duration
	Observe                func([]byte)
	Transform              func([]byte) ([]byte, error)
	Finish                 func(Result)
}

type Result struct {
	Outcome, Code string
	Status        int
	Terminal      []byte
	Observation   *connector.SocketObservation
	Uncertain     bool
}

type Error struct {
	Status        int
	Code, Message string
}

func (e *Error) Error() string { return e.Message }

func publicError(err error) *Error {
	var e *Error
	if errors.As(err, &e) && e.Status >= 400 && e.Status < 600 {
		return e
	}
	return &Error{500, "gateway_error", "Request failed."}
}

func (e *Error) payload() map[string]any {
	kind := "invalid_request_error"
	switch e.Status {
	case 401:
		kind = "authentication_error"
	case 403:
		kind = "permission_error"
	case 429:
		kind = "rate_limit_error"
	}
	return map[string]any{"type": "error", "status": e.Status, "error": map[string]string{"type": kind, "code": e.Code, "message": e.Message}}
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
		http.Error(w, "server shutting down", 503)
		return
	}
	key, err := h.config.Authenticate(r)
	if err != nil {
		e := publicError(err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(e.Status)
		json.NewEncoder(w).Encode(e.payload())
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	h.mu.Lock()
	h.stats.Sessions++
	maxBytes := h.config.MaxMessageBytes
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
				downstream.send(ctx, (&Error{400, "invalid_websocket_message", "Responses WebSocket requests must be JSON text messages."}).payload())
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
	if input.Type != "response.create" || input.Model == "" || parseErr != nil || len(input.Previous) > 1024 || strings.IndexFunc(input.Previous, unicode.IsControl) >= 0 {
		s.client.send(s.ctx, (&Error{400, "invalid_websocket_message", "Expected a response.create message."}).payload())
		return false
	}
	key, err := s.config.Authenticate(s.req)
	if err != nil || key != s.key {
		if err == nil {
			err = &Error{401, "invalid_api_key", "Invalid or expired API key."}
		}
		s.client.send(s.ctx, publicError(err).payload())
		return false
	}
	var u *upstream
	var preferred string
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
		return s.client.send(s.ctx, e.payload()) && e.Status != 401 && e.Status != 403
	}
	result := Result{Outcome: "failed", Code: "upstream_error", Status: 502}
	finish := func() {
		if a.Finish != nil {
			fn := a.Finish
			a.Finish = nil
			fn(result)
		}
	}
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
	if a.Body == nil {
		a.Body = data
	}
	var out request
	if json.Unmarshal(a.Body, &out) != nil || out.Type != "response.create" || out.Model == "" {
		return reject(Error{400, "invalid_request", "Invalid upstream request."})
	}
	k := poolKey{s.owner, fingerprint(a.Dial != nil, a.Identity, a.URL, a.Header, out.Model), a.RouteID}
	if out.Previous != input.Previous || (input.Previous != "" && (u == nil || u.key != k || !s.valid(u, input.Previous))) {
		return reject(Error{404, "previous_response_not_found", "Previous response was not found. Retrying the full request."})
	}
	if u == nil {
		u = s.take(func(x *upstream) bool { return x.key == k })
	}
	if u == nil {
		u, err = s.dial(s.ctx, a, k)
		if err != nil {
			return reject(Error{426, "websocket_unavailable", "WebSocket unavailable. Use POST /v1/responses."})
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
			return reject(Error{502, "upstream_error", "Upstream initialization failed."})
		}
	}
	if err := u.write(s.ctx, a.Body); err != nil {
		result.Uncertain = uncertain(err)
		return reject(Error{502, "upstream_error", "Upstream write failed."})
	}
	reuse, keep := s.relay(u, a, &result, finish)
	if reuse {
		s.release(u)
		u = nil
	}
	return keep
}

func (s *session) closeTooLarge() {
	s.client.conn.(socket).Conn.Close(websocket.StatusMessageTooBig, "request too large")
}
