package ws

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type failedClient struct {
	transport.Conn
	err error
}

func (c failedClient) Write(context.Context, websocket.MessageType, []byte) error { return c.err }

func TestTerminalDeliveryFailure(t *testing.T) {
	t.Parallel()
	const msg = `{"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}}`
	for _, tc := range []struct {
		delivery, code string
		writeErr       error
		transform      func([]byte) ([]byte, error)
	}{
		{"write_failed", "downstream_write_timeout", os.ErrDeadlineExceeded, nil},
		{"write_failed", "downstream_write_failed", io.ErrShortWrite, nil},
		{"disconnected", "client_disconnected", io.ErrClosedPipe, nil},
		{"transform_failed", "response_transform_failed", nil, func([]byte) ([]byte, error) { return nil, io.ErrUnexpectedEOF }},
	} {
		t.Run(tc.code, func(t *testing.T) {
			h := New(Config{})
			defer h.Close()
			s := session{Handler: h, ctx: t.Context(), client: &peer{conn: failedClient{err: tc.writeErr}}}
			u := &upstream{peer: &peer{frames: make(chan frame, 1)}}
			u.frames <- frame{data: []byte(msg)}
			var r Result
			reuse, keep := s.relay(u, Attempt{Transform: tc.transform}, &r, nil)
			if r.Committed != (tc.transform == nil) {
				t.Fatalf("commit state %t for %s", r.Committed, tc.code)
			}
			if reuse || keep || r.Code != tc.code || r.DeliveryOutcome != tc.delivery || string(r.Terminal) != msg || r.UpstreamStatus != 200 || r.Facts.Terminal != "completed" || r.Facts.UsageState != "final" || r.Facts.Usage == nil || r.Facts.Usage.InputTokens != 4 {
				t.Fatalf("unexpected result: %+v", r)
			}
		})
	}
}

func TestPrepareDenialWriteFailure(t *testing.T) {
	t.Parallel()
	var results []Result
	h := New(Config{Authenticate: func(*http.Request, bool) (string, error) { return "key", nil }, Admit: func(*http.Request, string, []byte) (Prepare, error) {
		return func(Route) (Attempt, error) {
			return Attempt{Finish: func(r Result) { results = append(results, r) }}, &Error{Status: 401, Code: "invalid_api_key"}
		}, nil
	}})
	defer h.Close()
	s := session{Handler: h, ctx: t.Context(), key: "key", req: httptest.NewRequest("GET", "/v1/responses", nil), client: &peer{conn: failedClient{err: io.ErrShortWrite}}}
	if s.handle(frame{data: []byte(`{"type":"response.create","model":"m"}`)}) || len(results) != 1 || results[0].DeliveryOutcome != "write_failed" || results[0].Status != 401 || results[0].Dispatch != transport.NotSent {
		t.Fatalf("results=%+v", results)
	}
}
