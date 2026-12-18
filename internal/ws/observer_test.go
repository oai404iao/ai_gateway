package ws_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	ipc "github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func TestChildFrameOutcomes(t *testing.T) {
	path := os.Getenv("GATEWAY_TEST_CONNECTOR")
	if path == "" {
		t.Skip("requires local connector executable")
	}
	bin, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	child, err := ipc.New(t.Context(), path, fmt.Sprintf("%x", sha256.Sum256(bin)))
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	for _, tc := range []struct {
		name      string
		frames    []string
		terminal  string
		uncertain bool
	}{
		{"invalid_completion", []string{`{"type":"response.completed","response":{"id":"resp1","end_turn":"false"}}`}, "failed", false},
		{"ignored_error", []string{`{"type":"error","error":{"code":"notice"}}`, `{"type":"response.completed","response":{"id":"resp1","usage":{"input_tokens":3,"output_tokens":1}}}`}, "completed", false},
		{"connector_classified_completion", []string{`{"type":"response.incomplete","response":{"id":"resp1","incomplete_details":{"reason":"interrupted"}}}`}, "completed", false},
		{"disconnected", []string{created}, "", true},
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
			h := ws.New(ws.Config{Authenticate: func(*http.Request, bool) (string, error) { return "key", nil }, Prepare: func(context.Context, *http.Request, []byte, ws.Route) (ws.Attempt, error) {
				return ws.Attempt{Dial: func(ctx context.Context) (ws.Upstream, error) { return child.Socket(ctx, 1<<20) }, Begin: func(_ context.Context, u ws.Upstream) error {
					s := u.(*ipc.Socket)
					s.Begin(ipc.Request{ID: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", Attempt: 1, Operation: "responses-ws", Base: mock.URL, Token: "synthetic", Metadata: map[string]any{"credential_id": "bbbbbbbb-bbbb-4bbb-abbb-bbbbbbbbbbbb", "affinity_hash": s.Session()}})
					return nil
				}, Finish: func(r ws.Result) { f.results <- r }}, nil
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
			want := "failed"
			if tc.terminal == "completed" {
				want = "succeeded"
			}
			res := f.finish(t, want)
			if res.Uncertain != tc.uncertain || res.Observation == nil || res.Observation.Facts.Terminal != tc.terminal {
				t.Fatalf("unexpected result: %+v facts: %+v", res, res.Observation)
			}
		})
	}
}
