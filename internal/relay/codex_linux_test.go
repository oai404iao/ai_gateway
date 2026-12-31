package relay_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func codexRelay(t *testing.T, ctx context.Context, base string) (*relay.Service, string) {
	t.Helper()
	return relayFixture(t, ctx, base, nil)
}

func relayFixture(t *testing.T, ctx context.Context, base string, setup func(*routing.Snapshot)) (*relay.Service, string) {
	t.Helper()
	return oauthRelayFixture(t, ctx, base, "codex", `{"account_id":"mock-account"}`, true, setup)
}

func oauthRelayFixture(t *testing.T, ctx context.Context, base, kind, data string, ws bool, setup func(*routing.Snapshot)) (*relay.Service, string) {
	t.Helper()
	s := fixtureService(t, ctx, base, kind, data, ws, setup)
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	return s, server.URL + "/v1/responses"
}

func fixtureService(t *testing.T, ctx context.Context, base, kind, data string, ws bool, setup func(*routing.Snapshot)) *relay.Service {
	t.Helper()
	return fixtureServiceIDs(t, ctx, base, kind, data, ws, setup, fixtureIDs{})
}

type fixtureIDs struct{ key, channel, credential string }

func fixtureServiceIDs(t *testing.T, ctx context.Context, base, kind, data string, ws bool, setup func(*routing.Snapshot), ids fixtureIDs) *relay.Service {
	t.Helper()
	db := testutil.SQLite(t)
	tx, err := db.BeginTx(ctx, nil)
	check(t, err)
	defer tx.Rollback()
	for _, stmt := range strings.Split(`
 CREATE TEMP TABLE fixture AS SELECT ag_md5_uuid('user') AS uid,ag_md5_uuid('group') AS grp,coalesce(nullif(:channel,''),ag_md5_uuid('channel')) AS ch,coalesce(nullif(:credential,''),ag_md5_uuid('channel')) AS cred,ag_md5_uuid('model') AS model,ag_md5_uuid('profile') AS profile;
 CREATE TEMP TABLE operations AS SELECT op,ag_md5_uuid('capability-'||op) AS capability,ag_md5_uuid('rule-'||op) AS rule,ag_md5_uuid('tier-'||op) AS tier FROM (SELECT 'responses-ws' AS op WHERE :ws UNION ALL SELECT 'responses');
 INSERT INTO users(id,email,display_name,role,status,balance_amount) SELECT uid,'relay@example.test','Relay','user','active','10' FROM fixture;
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
   SELECT model,'client-model','Relay Model',1000,'1','0.5','1','2',ag_now() FROM fixture;
 INSERT INTO routing_groups(id,name,enabled) SELECT grp,'relay',1 FROM fixture;
 INSERT INTO group_identity_registry(id,label,canonical_group_id) SELECT grp,'relay',grp FROM fixture;
 INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind) SELECT cred,'relay','oauth',json_array(:mock),:provider FROM fixture;
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,available_models)
   SELECT :provider,:data,cred,'relay','mock-account','mock-identity','mock-access','mock-refresh',ag_now(),json_array('wire-model') FROM fixture;
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url,enabled) SELECT ch,'relay',:provider,:mock,1 FROM fixture;
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT ch,grp,ch,cred,'relay',1 FROM fixture;
 INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids) SELECT coalesce(nullif(:key,''),ag_md5_uuid('key')),uid,'relay','local-parity-only','active',json_array(grp) FROM fixture;
 INSERT INTO model_routing_profiles(id,model_id) SELECT profile,model FROM fixture;
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models) SELECT capability,ch,op,1,json_array('wire-model') FROM fixture,operations;
 INSERT INTO channel_identity_registry(id,label,canonical_channel_id,capability_id) SELECT capability,op,ch,capability FROM fixture,operations;
 INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) SELECT rule,profile,op,1 FROM fixture,operations;
 INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) SELECT rule,op,ag_now(),rule FROM operations;
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT tier,rule,op,0,'weighted_random' FROM operations;
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) SELECT tier,op,op,capability,'wire-model',1 FROM operations`, ";") {
		var args []any
		for name, v := range map[string]any{"mock": base, "provider": kind, "data": data, "ws": ws, "key": ids.key, "channel": ids.channel, "credential": ids.credential} {
			if strings.Contains(stmt, ":"+name) {
				args = append(args, sql.Named(name, v))
			}
		}
		_, err = tx.ExecContext(ctx, stmt, args...)
		check(t, err)
	}
	check(t, tx.Commit())
	saveQuota(t, db, "relay", included())
	s := &relay.Service{CancelDrainTimeout: 2 * time.Second, DB: db, SQLite: true, Runtime: &routing.Runtime{}}
	check(t, s.Runtime.Reload(ctx, db, true))
	if setup != nil {
		setup(s.Runtime.Current())
	}
	return s
}

func TestCodexRelay(t *testing.T) {
	t.Parallel()
	t.Run("accepted", func(t *testing.T) { codexRoundTrip(t, false) })
	t.Run("late-rejection", func(t *testing.T) { codexRoundTrip(t, true) })
}

func codexRoundTrip(t *testing.T, late bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first := make(chan struct{})
	releaseEOF := make(chan struct{})
	t.Cleanup(cancel)
	var posts, upgrades atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/responses" || r.Header.Get("Authorization") != "Bearer mock-access" || r.Header.Get("X-Forbidden") != "" {
			t.Error("incorrect target, auth or forwarded headers")
		}
		if r.Method == "POST" {
			posts.Add(1)
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["model"] != "wire-model" || in["store"] != false || in["stream"] != true {
				t.Errorf("bad adapted HTTP body: %v", err)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"sse\"}}\r\n\r\n")
			w.(http.Flusher).Flush()
			select {
			case <-first:
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				t.Error("SSE first event buffered")
			}
			fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"id":"sse","model":"sse-model","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":2},"output_tokens":3,"attribution":{"hidden":1}}}}`+"\n\n")
			if late {
				w.(http.Flusher).Flush()
				select {
				case <-releaseEOF:
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
					t.Error("settlement waited for EOF")
				}
			}
			return
		}
		upgrades.Add(1)
		if !strings.Contains(r.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
			t.Error("upstream did not request deflate")
		}

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		exchange := func(kind, previous string, frames ...string) bool {
			_, raw, err := conn.Read(ctx)
			var msg map[string]any
			if err != nil || json.Unmarshal(raw, &msg) != nil || msg["type"] != kind {
				t.Errorf("upstream expected %s: %q, %v", kind, raw, err)
				return false
			}
			if kind == "response.create" && msg["model"] != "wire-model" || previous != "" && msg["previous_response_id"] != previous || kind == "response.interrupt" && msg["response_id"] != "r2" {
				t.Errorf("incorrect upstream message: %s", raw)
			}
			for _, s := range frames {
				if err := conn.Write(ctx, websocket.MessageText, []byte(s)); err != nil {
					t.Error(err)
					return false
				}
			}
			return true
		}
		if !exchange("response.create", "", `{"type":"response.completed","response":{"id":"r1","model":"ws-model","usage":{"input_tokens":4,"output_tokens":1,"attribution":"hidden"}}}`) {
			return
		}
		if !exchange("response.create", "r1", `{"type":"response.created","response":{"id":"r2"}}`) {
			return
		}
		if late {
			exchange("response.interrupt", "", `{"type":"response.completed","response":{"id":"r2","model":"interrupt-model","usage":{"input_tokens":5,"output_tokens":2}}}`, `{"type":"response.interrupt.failed","response_id":"r2"}`)
			return
		}
		exchange("response.interrupt", "", `{"type":"response.cancelled"}`, `{"type":"response.interrupt.accepted","response_id":"r2"}`, `{"type":"response.incomplete","response":{"id":"r2","model":"interrupt-model","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":5,"output_tokens":2}}}`)
	}))
	t.Cleanup(mock.Close)
	s, endpoint := codexRelay(t, ctx, mock.URL+"/api")
	client := &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(`{"model":"client-model","stream":true,"store":true,"input":"hi"}`))
	check(t, err)
	header := http.Header{"Authorization": {"Bearer local-parity-only"}, "X-Forbidden": {"private"}}
	req.Header = header.Clone()
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	check(t, err)
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	line, err := reader.ReadString('\n')
	if err != nil || res.StatusCode != 200 || !strings.Contains(line, "response.created") {
		t.Fatalf("HTTP %d: %q %v", res.StatusCode, line, err)
	}
	close(first)
	if late {
		var n int
		for deadline := time.Now().Add(4 * time.Second); n == 0 && time.Now().Before(deadline); {
			check(t, s.Drain(ctx))
			check(t, s.DB.QueryRow("SELECT COUNT(*) FROM request_settlements").Scan(&n))
			time.Sleep(10 * time.Millisecond)
		}
		close(releaseEOF)
		if n != 1 {
			t.Fatal("terminal event was not settled before upstream EOF")
		}
	}
	tail, err := io.ReadAll(reader)
	check(t, err)
	if !bytes.Contains(tail, []byte("response.completed")) || bytes.Contains(tail, []byte("attribution")) {
		t.Fatalf("SSE tail %q", tail)
	}
	dial := func() *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: header, HTTPClient: client})
		check(t, err)
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	exchange := func(c *websocket.Conn, msg string, events ...string) {
		t.Helper()
		check(t, c.Write(ctx, websocket.MessageText, []byte(msg)))
		for _, kind := range events {
			_, raw, err := c.Read(ctx)
			var e struct{ Type string }
			if err != nil || json.Unmarshal(raw, &e) != nil || e.Type != kind || bytes.Contains(raw, []byte("attribution")) {
				t.Fatalf("expected %s, received %q: %v", kind, raw, err)
			}
		}
	}
	c := dial()
	exchange(c, `{"type":"response.create","model":"client-model"}`, "response.completed")
	c.CloseNow()
	c = dial()
	exchange(c, `{"type":"response.create","model":"client-model","previous_response_id":"r1"}`, "response.created")
	events := []string{"response.cancelled", "response.interrupt.accepted", "response.incomplete"}
	if late {
		events = []string{"response.completed", "response.interrupt.failed"}
	}
	exchange(c, `{"type":"response.interrupt","response_id":"r2"}`, events...)
	if upgrades.Load() != 1 || posts.Load() != 1 {
		t.Errorf("upstream calls POST=%d upgrade=%d", posts.Load(), upgrades.Load())
	}
	var n int
	for (n < 3 || s.Load().Routed != 0) && ctx.Err() == nil {
		check(t, s.Drain(ctx))
		check(t, s.DB.QueryRow("SELECT COUNT(*) FROM request_settlements").Scan(&n))
		if n < 3 || s.Load().Routed != 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	check(t, s.Drain(ctx))
	check(t, s.DB.QueryRow(`SELECT COUNT(*) FROM request_logs WHERE provider_kind='codex' AND upstream_credential_id=ag_md5_uuid('channel') AND NOT allow_extra_credits AND expected_funding_source='subscription' AND actual_funding_source IS NULL AND credits_cost IS NULL AND credits_unit IS NULL`).Scan(&n))
	if n != 3 {
		t.Fatalf("missing HTTP/WS funding observations: %d", n)
	}
	wantTerminal := "interrupted"
	if late {
		wantTerminal = "completed"
	}
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs WHERE response_model='interrupt-model' AND upstream_outcome=$1 AND delivery_outcome='delivered' AND usage_state='final' AND calculated_amount='0.009'`, wantTerminal).Scan(&n))
	if n != 1 || s.Load().Ledger.Committed != 3 || s.Load().Routing.Requests != 3 {
		t.Fatalf("interrupt=%d, load=%+v", n, s.Load())
	}
	rows, err := s.DB.Query(`SELECT l.response_model,l.request_protocol,l.outcome,f.input_tokens,f.output_tokens,s.cost_amount FROM request_logs l JOIN request_metering_facts f ON l.id=f.id JOIN request_settlements s ON s.request_id=f.id ORDER BY l.response_model`)
	check(t, err)
	defer rows.Close()
	var logs []string
	for rows.Next() {
		var m, p, outcome, cost string
		var in, out int
		check(t, rows.Scan(&m, &p, &outcome, &in, &out, &cost))
		logs = append(logs, fmt.Sprintf("%s %s %s %d %d %s", m, p, outcome, in, out, cost))
	}
	check(t, rows.Err())
	if strings.Join(logs, "\n") != "interrupt-model websocket succeeded 5 2 0.009\nsse-model sse succeeded 10 3 0.015\nws-model websocket succeeded 4 1 0.006" {
		t.Fatalf("unexpected metering: %v", logs)
	}
	var balance, used string
	check(t, s.DB.QueryRow(`SELECT u.balance_amount,k.quota_used_amount FROM users u JOIN api_keys k ON u.id=k.user_id WHERE u.email='relay@example.test'`).Scan(&balance, &used))
	if balance != "9.97" || used != "0.03" {
		t.Fatalf("balance=%s quota=%s", balance, used)
	}
}
