package relay_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestUndispatchedLogs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, protocol, model, extra string
		status                       int
		code                         string
	}{
		{"unknown", "non_stream", "missing", "", 404, "model_not_found"},
		{"unauthorized", "sse", "client-model", "", 404, "model_not_found"},
		{"expired channel", "sse", "client-model", "", 503, "no_healthy_channel"},
		{"invalid tier", "non_stream", "client-model", `,"service_tier":"unavailable"`, 400, ""},
		{"ws unknown", "websocket", "missing", "", 404, "model_not_found"},
		{"ws expired", "websocket", "client-model", "", 426, "websocket_unavailable"},
		{"ws http only", "websocket", "client-model", "", 426, "websocket_unavailable"},
		{"ws missing pin", "websocket", "client-model", `,"previous_response_id":"missing"`, 404, "previous_response_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			mock := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("dispatched") }))
			defer mock.Close()
			s, url := relayFixture(t, ctx, mock.URL, func(snap *routing.Snapshot) {
				wsRoute := *snap.Routes[[2]string{"responses-ws", "client-model"}]
				healthy := *wsRoute.Candidates[0]
				for _, route := range snap.Routes {
					c := route.Candidates[0]
					c.Provider = "general"
					c.Auth = "bearer"
					if tc.name == "unauthorized" {
						c.Group = "denied"
					}
					if tc.name != "ws missing pin" {
						c.TokenExpiry = time.Now().Add(-time.Minute)
					}
				}
				if tc.protocol == "websocket" {
					if tc.name == "ws http only" {
						delete(snap.Routes, [2]string{"responses-ws", "client-model"})
					}
					healthy.Provider = "general"
					healthy.Auth = "bearer"
					wsRoute.Model = "handshake-model"
					wsRoute.Candidates = []*routing.Candidate{&healthy}
					snap.Routes[[2]string{"responses-ws", wsRoute.Model}] = &wsRoute
				}
			})
			read := lifecycleReader(t, s)
			hdr := http.Header{"Authorization": {"Bearer local-parity-only"}, "Content-Type": {"application/json"}}
			body := fmt.Sprintf(`{"model":%q,"reasoning":{"effort":"HIGH"}%s`, tc.model, tc.extra)
			if tc.protocol == "websocket" {
				c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: hdr})
				check(t, err)
				defer c.CloseNow()
				if tc.name == "ws missing pin" {
					snap := s.Runtime.Current()
					cfg := snap.Settings
					cfg.Health.Threshold = 1
					key := snap.Authenticate("local-parity-only")
					route := snap.Routes[[2]string{"responses-ws", "client-model"}]
					s.State.Pick(route, key, nil, routing.Preference{}).ConnectionFailed(&cfg)
					for _, route := range snap.Routes {
						if route.Operation == "responses-ws" && s.State.Available(route, key, clientinfo.Client{Kind: clientinfo.Other}) {
							t.Fatal("expected all WS channels to be cooling down after upgrade")
						}
					}
				}
				check(t, c.Write(ctx, websocket.MessageText, []byte(body+`,"type":"response.create"}`)))
				_, data, err := c.Read(ctx)
				check(t, err)
				var msg struct {
					Status int
					Error  struct{ Code string }
				}
				check(t, json.Unmarshal(data, &msg))
				if msg.Status != tc.status || msg.Error.Code != tc.code {
					t.Fatalf("unexpected WS response: %s", data)
				}
			} else {
				if tc.protocol == "sse" {
					body += `,"stream":true`
				}
				req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(body+`}`))
				check(t, err)
				req.Header = hdr
				res, err := http.DefaultClient.Do(req)
				check(t, err)
				res.Body.Close()
				if res.StatusCode != tc.status {
					t.Fatal(res.StatusCode)
				}
			}
			check(t, s.Drain(ctx))
			var logs int
			check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs`).Scan(&logs))
			if tc.code == "" {
				if logs != 0 || s.Ledger.Stats().Committed != 0 {
					t.Error("logged unsupported tier")
				}
				return
			}
			if logs != 1 {
				t.Fatalf("got %d request logs, want 1", logs)
			}
			life := read()
			if len(life["attempts"].([]any)) != 0 || life["routing_stop"] == nil {
				t.Fatal(life)
			}
			if tc.name == "unauthorized" && (life["routing_stop"] != "unauthorized" || life["excluded"].(map[string]any)["unauthorized"] != float64(1)) {
				t.Fatal(life)
			}
			var outcome, code, protocol, summary, model, state string
			var status int
			var known, noUsage, noFee, zeroFee bool
			check(t, s.DB.QueryRow(`SELECT l.outcome,l.error_code,l.response_status_code,l.request_protocol,l.error_summary,l.client_model,f.amount_state,
 l.model_id IS NOT NULL AND l.model_rule_id IS NOT NULL,
 l.channel_id IS NULL AND l.channel_group_id IS NULL AND l.upstream_model IS NULL AND l.ttft_ms IS NULL AND l.input_tokens IS NULL AND l.output_tokens IS NULL AND l.price_unit_tokens IS NULL AND l.currency IS NULL AND f.upstream_credential_id IS NULL,
 l.cost_amount IS NULL AND f.cost_amount IS NULL AND r.request_id IS NULL,
 coalesce(l.cost_amount='0' AND f.cost_amount='0' AND r.cost_amount='0',false)
 FROM request_logs l JOIN request_metering_facts f USING(id) LEFT JOIN request_settlements r ON r.request_id=l.id
 WHERE l.upstream_outcome='not_started' AND l.delivery_outcome='not_committed' AND l.usage_state='missing' AND l.requested_service_tier='default' AND l.reasoning_effort='high' AND l.service_tier IS NULL`).Scan(&outcome, &code, &status, &protocol, &summary, &model, &state, &known, &noUsage, &noFee, &zeroFee))
			if code != tc.code || status != tc.status || protocol != tc.protocol || model != tc.model || !strings.Contains(summary, tc.code) || !noUsage {
				t.Fatal(code, status, protocol, model, summary, noUsage)
			}
			if tc.code == "model_not_found" {
				if !strings.Contains(summary, "The model `"+tc.model+"` does not exist or is unavailable.") || !strings.Contains(summary, `"param": "model"`) {
					t.Fatal(summary)
				}
				if outcome != "rejected" || known || state != "not_applicable" || !noFee {
					t.Fatal(outcome, known, state, noFee)
				}
			} else if outcome != "failed" || !known || state != "zero_by_policy" || !zeroFee {
				t.Fatal(outcome, known, state, zeroFee)
			}
		})
	}
}
