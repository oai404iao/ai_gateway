package ws_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func TestCodexFrameOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		frames          []string
		terminal, usage string
		incomplete      bool
	}{
		{"bad_usage", []string{`{"type":"response.completed","response":{"id":"resp1","usage":"bad"}}`}, "completed", "invalid", false},
		{"partial_usage", []string{`{"type":"response.completed","response":{"id":"resp1","usage":{"input_tokens":3}}}`}, "completed", "partial", false},
		{"conflicting_usage", []string{`{"type":"response.completed","usage":{"input_tokens":4,"output_tokens":1},"response":{"id":"resp1","usage":{"input_tokens":3,"output_tokens":1}}}`}, "completed", "partial", false},
		{"matching_usage", []string{`{"type":"response.completed","usage":{"input_tokens":3,"output_tokens":1},"response":{"id":"resp1","usage":{"input_tokens":3,"output_tokens":1}}}`}, "completed", "final", false},
		{"invalid_completion", []string{`{"type":"response.completed","response":{"id":"resp1","end_turn":"false"}}`}, "failed", "invalid", false},
		{"ignored_error", []string{`{"type":"error","error":{"code":"notice"}}`, `{"type":"response.completed","response":{"id":"resp1","usage":{"input_tokens":3,"output_tokens":1}}}`}, "completed", "final", false},
		{"unsolicited_interrupt", []string{`{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"}}}`}, "failed", "missing", false},
		{"disconnected", []string{created}, "", "missing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.CloseNow()
				if _, _, err = c.Read(ctx); err != nil {
					t.Error(err)
					return
				}
				for _, msg := range tc.frames {
					if err = c.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
						t.Error(err)
						return
					}
				}
			}))
			defer mock.Close()
			f := &fixture{ctx: ctx, results: make(chan ws.Result, 1)}
			h := ws.New(ws.Config{Authenticate: func(*http.Request, bool) (string, error) { return "key", nil }, Admit: func(*http.Request, string, []byte) (ws.Prepare, error) {
				return func(ws.Route) (ws.Attempt, error) {
					return ws.Attempt{URL: "ws" + strings.TrimPrefix(mock.URL, "http"), Observer: codex.Provider{}.Observer("responses-ws", true), Finish: func(r ws.Result) { f.results <- r }}, nil
				}, nil
			}})
			srv := httptest.NewServer(h)
			defer srv.Close()
			defer h.Close()
			f.addr = "ws" + strings.TrimPrefix(srv.URL, "http")
			c := f.connect(t, "key")
			f.send(t, c, `{"type":"response.create","model":"test","input":[]}`)
			for _, msg := range tc.frames {
				f.expect(t, c, msg)
			}
			res := f.finish(t, "delivered", tc.terminal)
			if (res.Code == "upstream_incomplete") != tc.incomplete || res.Facts.UsageState != tc.usage {
				t.Fatalf("unexpected result: %+v facts: %+v", res, res.Facts)
			}
		})
	}
}
