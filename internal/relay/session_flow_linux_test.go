package relay_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

// Wire model aliases identify the actual channel at the loopback peer, independently of the binding row.
type sessionFlow struct {
	wsReload
	h          http.Handler
	posts      atomic.Int32
	refuseDial atomic.Bool
	dropDial   atomic.Bool
	stallDial  atomic.Bool
	paid       int
}

func newSessionFlow(t *testing.T) *sessionFlow {
	t.Helper()
	return newSessionFlowWithConfig(t, nil)
}

func newSessionFlowWithConfig(t *testing.T, configure func(*relay.Service)) *sessionFlow {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	f := &sessionFlow{wsReload: wsReload{ctx: ctx, seen: make(chan wsCreate, 8)}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if f.stallDial.Load() {
			f.handshakes.Add(1)
			select {
			case <-r.Context().Done():
			case <-f.ctx.Done():
			}
			return
		}
		if f.dropDial.Load() {
			f.handshakes.Add(1)
			panic(http.ErrAbortHandler)
		}
		if f.refuseDial.Load() {
			f.handshakes.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.upstream(w, r)
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		f.posts.Add(1)
		var msg wsCreate
		msg.header = r.Header.Clone()
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
			return
		}
		msg.intentErr = f.s.DB.QueryRowContext(ctx, `SELECT id FROM request_intents WHERE (SELECT count(*) FROM request_intents)=1`).Scan(&msg.intent)
		f.seen <- msg
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			io.WriteString(w, `{"id":"chat","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`)
			return
		}
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	})
	up := httptest.NewServer(mux)
	t.Cleanup(up.Close)
	f.s = publicationService(t, up.URL)
	if configure != nil {
		configure(f.s)
	}
	f.h = f.s.Handler()
	t.Cleanup(func() {
		f.s.Close()
		check(t, f.s.Drain(f.ctx))
	})
	f.topology(t)
	return f
}

func (f *sessionFlow) topology(t *testing.T) {
	t.Helper()
	var q strings.Builder
	models := func(name string) string {
		if f.s.SQLite {
			return `'["` + name + `"]'`
		}
		return `ARRAY['` + name + `']`
	}
	fmt.Fprintf(&q, `UPDATE channel_capabilities SET available_models=%s,updated_at=ag_now();
 UPDATE model_capability_candidates SET upstream_model='B';
 UPDATE upstream_channels SET name='B',updated_at=ag_now();
 INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids) SELECT '%s',user_id,'second','second-local','active',allowed_group_ids FROM api_keys;
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
 VALUES('%s','alternate','Alternate',1000,'1','0.5','1','2',ag_now());
 INSERT INTO model_routing_profiles(id,model_id) SELECT '%s',id FROM models WHERE source_model_id='alternate';`, models("B"), uuid.NewString(), uuid.NewString(), uuid.NewString())
	for _, name := range []string{"A", "C"} {
		fmt.Fprintf(&q, `INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled,lock_session)
 SELECT '%s',group_id,access_id,credential_id,'%s',TRUE,%t FROM upstream_channels WHERE name='B';`, uuid.NewString(), name, name == "A")
	}
	for _, pair := range []struct{ channel, operation string }{{"A", "responses"}, {"A", "responses-ws"}, {"A", "chat_completion"}, {"B", "chat_completion"}, {"C", "responses"}} {
		id := uuid.NewString()
		fmt.Fprintf(&q, `INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models)
 SELECT '%[1]s',id,'%[2]s',TRUE,%[3]s FROM upstream_channels WHERE name='%[4]s';
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id)
 SELECT id,'%[2]s',ag_now(),channel_id,id FROM channel_capabilities WHERE id='%[1]s';`, id, pair.operation, models(pair.channel), pair.channel)
	}
	for _, r := range []struct{ model, op, order string }{
		{"client-model", "responses", "BA"}, {"client-model", "responses-ws", "BA"}, {"client-model", "chat_completion", "AB"},
		{"alternate", "responses", "CBA"}, {"alternate", "responses-ws", "BA"},
	} {
		if r.model == "alternate" || r.op == "chat_completion" {
			fmt.Fprintf(&q, `INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled)
 SELECT '%[1]s',p.id,'%[2]s',TRUE FROM model_routing_profiles p JOIN models m ON m.id=p.model_id WHERE m.source_model_id='%[3]s';
 INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) VALUES('%[1]s','%[2]s',ag_now(),'%[1]s');`, uuid.NewString(), r.op, r.model)
		}
		for priority, name := range r.order {
			if r.model == "client-model" && r.op != "chat_completion" && name == 'B' {
				continue
			}
			fmt.Fprintf(&q, `INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy)
 SELECT '%[1]s',r.id,r.operation,%[2]d,'weighted_random' FROM model_operation_rules r JOIN model_routing_profiles p ON p.id=r.model_routing_profile_id JOIN models m ON m.id=p.model_id WHERE m.source_model_id='%[3]s' AND r.operation='%[4]s';
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight)
 SELECT '%[1]s',c.operation,c.operation,c.id,ch.name,1 FROM channel_capabilities c JOIN upstream_channels ch ON c.channel_id=ch.id WHERE c.operation='%[4]s' AND ch.name='%[5]c';`, uuid.NewString(), priority, r.model, r.op, name)
		}
	}
	publishChange(t, f.s, q.String())
}

func (f *sessionFlow) restart(t *testing.T) {
	t.Helper()
	old := f.s
	old.Close()
	check(t, old.Drain(f.ctx))
	f.s = &relay.Service{DB: old.DB, SQLite: old.SQLite, Runtime: &routing.Runtime{}, TransportSocket: old.TransportSocket, CancelDrainTimeout: old.CancelDrainTimeout}
	check(t, f.s.Reload(f.ctx))
	f.h = f.s.Handler()
}

func (f *sessionFlow) drain(t *testing.T) {
	t.Helper()
	for f.s.Load().Routing.InFlight != 0 && f.ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	check(t, f.ctx.Err())
	check(t, f.s.Drain(f.ctx))
}

func (f *sessionFlow) settle(t *testing.T, wire string, cost float64) wsCreate {
	t.Helper()
	var msg wsCreate
	select {
	case msg = <-f.seen:
	default:
		t.Fatal("upstream saw no request")
	}
	check(t, msg.intentErr)
	f.drain(t)
	var amount float64
	check(t, f.s.DB.QueryRowContext(f.ctx, `SELECT s.cost_amount FROM request_settlements s JOIN request_metering_facts m ON m.id=s.request_id AND m.cost_amount=s.cost_amount
 WHERE m.id=$1 AND m.outcome='succeeded' AND m.upstream_model=$2 AND m.input_tokens=4 AND m.output_tokens=1`, msg.intent, msg.Model).Scan(&amount))
	f.paid++
	t.Logf("wire=%s conn=%d previous=%s intent=%s settled=%g", msg.Model, msg.connection, msg.Previous, msg.intent, amount)
	if msg.Model != wire || amount != cost {
		t.Fatalf("want wire=%s cost=%g", wire, cost)
	}
	return msg
}

func (f *sessionFlow) rows(t *testing.T, want ...string) {
	t.Helper()
	f.drain(t)
	var paid, pending int
	check(t, f.s.DB.QueryRowContext(f.ctx, `SELECT count(*),(SELECT count(*) FROM request_intents) FROM request_settlements WHERE CAST(cost_amount AS REAL)>0`).Scan(&paid, &pending))
	rows, err := f.s.DB.QueryContext(f.ctx, `SELECT k.name,CASE WHEN c.deleted_at IS NULL THEN c.name ELSE 'deleted' END,b.locked,b.revision FROM session_channel_bindings b JOIN api_keys k ON k.id=b.api_key_id JOIN upstream_channels c ON c.id=b.channel_id`)
	check(t, err)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var key, channel string
		var locked bool
		var revision int
		check(t, rows.Scan(&key, &channel, &locked, &revision))
		got = append(got, fmt.Sprintf("%s:%s:%t:%d", key, channel, locked, revision))
	}
	check(t, rows.Err())
	slices.Sort(got)
	t.Logf("bindings=%v posts=%d handshakes=%d creates=%d paid=%d pending=%d", got, f.posts.Load(), f.handshakes.Load(), f.creates.Load(), paid, pending)
	if !slices.Equal(got, want) || paid != f.paid || pending != 0 || int(f.posts.Load()+f.creates.Load()) != f.paid {
		t.Fatalf("want bindings=%v and %d paid dispatches without outstanding intents", want, f.paid)
	}
}

const (
	flowMain = `{"model":"client-model","prompt_cache_key":"shared"}`
	flowAlt  = `{"model":"alternate"}`
	flowChat = `{"model":"client-model","messages":[{"role":"user","content":"hello"}]}`

	flowLocked = "session_channel_unavailable"
)

func (f *sessionFlow) post(t *testing.T, body string, h http.Header, status int, code string) {
	t.Helper()
	r := inputRequest(strings.NewReader(body))
	if body == flowChat {
		r.URL.Path = "/v1/chat/completions"
	}
	for key, values := range h {
		r.Header[http.CanonicalHeaderKey(key)] = values
	}
	w := inputPost(f.h, r)
	if w.Code != status || code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("want %d %s; got %d %s", status, code, w.Code, w.Body)
	}
}

func (f *sessionFlow) sent(t *testing.T, body string, h http.Header, wire string) {
	t.Helper()
	f.post(t, body, h, 200, "")
	f.settle(t, wire, .006)
}

func TestSessionFlowOrdinary(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"Session-Id": {"same"}}
	f.sent(t, flowMain, h, "B")
	f.restart(t)
	f.sent(t, flowAlt, h, "B")
	f.sent(t, flowChat, h, "B")
	f.rows(t, "parity:B:false:3")
	second := h.Clone()
	second.Set("Authorization", "Bearer second-local")
	f.sent(t, flowAlt, second, "C")
	f.rows(t, "parity:B:false:3", "second:C:false:1")
	publishChange(t, f.s, flowDisableB)
	f.sent(t, flowAlt, h, "C")
	publishChange(t, f.s, flowEnableB+`; UPDATE model_capability_tiers SET priority=3 WHERE priority=0 AND id IN (SELECT tier_id FROM model_capability_candidates WHERE upstream_model='C')`)
	f.sent(t, flowAlt, h, "C")
	f.rows(t, "parity:C:false:5", "second:C:false:1")
}

const (
	flowDisableB = `UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now() WHERE name='B'`
	flowEnableB  = `UPDATE upstream_channels SET enabled=TRUE,updated_at=ag_now() WHERE name='B'`
	flowOnlyB    = `UPDATE api_keys SET allowed_group_ids='[]',updated_at=ag_now() WHERE name='parity';
 INSERT INTO api_key_channel_grants(api_key_id,channel_id) SELECT k.id,c.id FROM api_keys k,upstream_channels c WHERE k.name='parity' AND c.name='B'`
)

func (f *sessionFlow) dial(t *testing.T, h http.Header) {
	t.Helper()
	if f.gateway == "" {
		server := httptest.NewServer(f.h)
		t.Cleanup(server.Close)
		f.gateway = server.Listener.Addr().String()
	}
	h = h.Clone()
	h.Set("Authorization", "Bearer local-parity-only")
	c, _, err := websocket.Dial(f.ctx, "ws://"+f.gateway+"/v1/responses", &websocket.DialOptions{HTTPHeader: h})
	check(t, err)
	t.Cleanup(func() { c.CloseNow() })
	f.client = c
}

func (f *sessionFlow) create(t *testing.T, body string) wsReply {
	t.Helper()
	check(t, f.client.Write(f.ctx, websocket.MessageText, []byte(body)))
	var reply wsReply
	check(t, wsjson.Read(f.ctx, f.client, &reply))
	return reply
}

func (f *sessionFlow) completed(t *testing.T, body, wire, previous string, conn int32) wsCreate {
	t.Helper()
	reply := f.create(t, body)
	if reply.Type != "response.completed" || reply.Response.ID != fmt.Sprintf("resp%d", f.creates.Load()) {
		t.Fatal(reply)
	}
	msg := f.settle(t, wire, .006)
	if msg.Type != "response.create" || msg.Previous != previous || msg.connection != conn {
		t.Fatalf("unexpected create: %+v", msg)
	}
	return msg
}

func (f *sessionFlow) rejected(t *testing.T, body string, status int, code string) {
	t.Helper()
	connections, creates := f.handshakes.Load(), f.creates.Load()
	reply := f.create(t, body)
	if reply.Status != status || reply.Error.Code != code || f.handshakes.Load() != connections || f.creates.Load() != creates {
		t.Fatalf("reply=%+v handshakes=%d creates=%d", reply, f.handshakes.Load(), f.creates.Load())
	}
}

func TestSessionFlowOMP(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"User-Agent": {"omp/19.8.15"}, "X-Session-Id": {"omp-one"}}
	f.sent(t, flowMain, h, "B")
	publishChange(t, f.s, flowDisableB)
	f.sent(t, flowMain, h, "A")
	publishChange(t, f.s, flowEnableB)
	f.restart(t)
	f.dial(t, http.Header{"User-Agent": {""}, "Session-Id": {"omp-one"}})
	f.completed(t, retireCreate, "A", "", 1)
	f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "A", "resp1", 1)
	f.sent(t, flowChat, h, "A")
	f.sent(t, flowAlt, h, "A")
	f.rows(t, "parity:A:true:6")
	publishChange(t, f.s, flowOnlyB)
	f.rejected(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp2"}`, 409, flowLocked)
	f.rows(t, "parity:A:true:6")
}

func TestSessionFlowExactRoute(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"Session-Id": {"moving"}}
	f.dial(t, h)
	f.completed(t, retireCreate, "B", "", 1)
	publishChange(t, f.s, `UPDATE channel_capabilities SET enabled=FALSE,updated_at=ag_now()
 WHERE operation='responses' AND channel_id=(SELECT id FROM upstream_channels WHERE name='B')`)
	f.post(t, `{"model":"alternate","previous_response_id":"resp1"}`, h, 404, "previous_response_not_found")
	f.sent(t, flowAlt, h, "C")
	f.rows(t, "parity:C:false:2")
	f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "B", "resp1", 1)
	f.rows(t, "parity:B:false:3")
	f.sent(t, flowMain, h, "A")
	f.missing(t, "resp2")
	f.rows(t, "parity:A:true:4")
}

func TestSessionFlowContinuation(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	publishChange(t, f.s, flowDisableB)
	f.dial(t, http.Header{"Originator": {"codex_cli_rs"}})
	const first = `{"type":"response.create","model":"client-model","client_metadata":{"session_id":"root"}}`
	f.completed(t, first, "A", "", 1)
	f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "A", "resp1", 1)
	f.rows(t, "parity:A:true:2")
	f.rejected(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp2","client_metadata":{"session_id":"different"}}`, 404, "previous_response_not_found")
	f.completed(t, first, "A", "", 2)
	f.rejected(t, `{"type":"response.create","model":"alternate","previous_response_id":"resp3","client_metadata":{"session_id":"root"}}`, 404, "previous_response_not_found")
	f.completed(t, first, "A", "", 3)
	publishChange(t, f.s, `UPDATE upstream_credentials SET secret='rotated',revision='ea5c85dd-c7ba-4550-a0bb-3413ef5a2e79',updated_at=ag_now()`)
	f.missing(t, "resp4")
	f.rejected(t, `{"type":"response.create","model":"missing","client_metadata":{"session_id":"root"}}`, 409, flowLocked)
	f.rows(t, "parity:A:true:4")
}

func TestSessionFlowUpgrade(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	publishChange(t, f.s, flowDisableB)
	f.dial(t, http.Header{"Session-Id": {"idle"}})
	f.rows(t)
	f.client.CloseNow()
	drainInterruptSession(t, f.ctx, f.s)
	f.dial(t, http.Header{})
	f.rejected(t, retireCreate, 400, "session_id_required")
	f.rows(t)
	f.refuseDial.Store(true)
	f.dial(t, http.Header{"Session-Id": {"refused"}})
	if reply := f.send(t, ""); reply.Status != 426 || reply.Error.Code != "websocket_unavailable" || f.handshakes.Load() != 1 {
		t.Fatal(reply, f.handshakes.Load())
	}
	f.rows(t)
	publishChange(t, f.s, `UPDATE upstream_channels SET allowed_clients='["codex"]',updated_at=ag_now() WHERE name='A'`)
	_, res, err := websocket.Dial(f.ctx, "ws://"+f.gateway+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer local-parity-only"}, "User-Agent": {"pi/1.12.0"}, "Session-Id": {"denied"},
	}})
	if err == nil || res == nil || res.StatusCode != 426 || f.handshakes.Load() != 1 {
		t.Fatalf("upgrade: %v %v handshakes=%d", err, res, f.handshakes.Load())
	}
	f.rows(t)
}

func TestSessionFlowLockedHandshakeRefusal(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"Session-Id": {"locked"}}
	f.sent(t, flowChat, h, "A")
	f.refuseDial.Store(true)
	f.dial(t, h)
	f.missing(t, "unknown")
	if reply := f.send(t, ""); reply.Status != 409 || reply.Error.Code != flowLocked || f.handshakes.Load() != 1 {
		t.Fatal(reply, f.handshakes.Load())
	}
	f.rows(t, "parity:A:true:1")
}

func TestSessionFlowHandshakeEOF(t *testing.T) {
	t.Parallel()
	testSessionFlowHandshake(t, nil, func(f *sessionFlow) { f.dropDial.Store(true) })
}

func TestSessionFlowHandshakeTimeout(t *testing.T) {
	t.Parallel()
	testSessionFlowHandshake(t, func(s *relay.Service) { s.WSDialTimeout = 150 * time.Millisecond }, func(f *sessionFlow) { f.stallDial.Store(true) })
}

func testSessionFlowHandshake(t *testing.T, configure func(*relay.Service), failDial func(*sessionFlow)) {
	for _, tc := range []struct {
		name, body, channel, binding string
		status                       int
		code                         string
	}{
		{"locked", flowChat, "A", "parity:A:true:1", 409, flowLocked},
		{"ordinary", flowMain, "B", "parity:B:false:1", 426, "websocket_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSessionFlowWithConfig(t, configure)
			h := http.Header{"Session-Id": {"handshake"}}
			f.sent(t, tc.body, h, tc.channel)
			failDial(f)
			f.dial(t, h)
			reply := f.send(t, "")
			t.Logf("status=%d code=%s handshakes=%d", reply.Status, reply.Error.Code, f.handshakes.Load())
			if reply.Status != tc.status || reply.Error.Code != tc.code || f.handshakes.Load() != 1 {
				t.Fatal(reply, f.handshakes.Load())
			}
			f.rows(t, tc.binding)
		})
	}
}

func TestSessionFlowSources(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	const id = "ce111d5a-ee6d-4390-8d45-e016f491240d"
	f.sent(t, flowChat, http.Header{"X-Claude-Code-Session-Id": {strings.ToUpper(id)}}, "A")
	f.sent(t, flowMain, http.Header{"User-Agent": {"grok-shell/1"}, "X-Grok-Session-Id": {id}, "X-Grok-Conv-Id": {"turn-summary-x"}}, "A")
	f.sent(t, flowMain, http.Header{"User-Agent": {"ZcOdE/4"}, "X-Session-Id": {id}}, "A")
	f.sent(t, flowMain, http.Header{"User-Agent": {"pi/1"}, "X-DeepSeek-Harness-Session-Id": {id}}, "A")
	f.sent(t, flowMain, http.Header{"Session-Id": {id, id}}, "A")
	f.rows(t, "parity:A:true:5")
}

func TestSessionFlowPi(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	publishChange(t, f.s, flowDisableB)
	f.sent(t, flowMain, http.Header{"User-Agent": {"pi/1.12.0"}, "Session-Id": {"pi-one"}}, "A")
	noID := http.Header{"User-Agent": {"pi/1.12.0"}}
	f.post(t, flowChat, noID, 400, "session_id_required")
	publishChange(t, f.s, flowEnableB)
	f.sent(t, flowChat, noID, "B")
	f.sent(t, flowMain, http.Header{"Connection": {"sESsIon-Id"}, "Session-Id": {"pi-one"}}, "B")
	f.post(t, flowMain, http.Header{"Session-Id": {"pi-one", "different"}}, 400, "invalid_session_id")
	f.rows(t, "parity:A:true:1")
}

func (f *sessionFlow) affinity(t *testing.T) {
	t.Helper()
	const policy = `'{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"value_regex":null,"ttl_seconds":60,"key_sources":[{"type":"json_pointer","pointer":"/prompt_cache_key"}]}]}'`
	expr := map[bool]string{true: `json_set(value,'$.session_affinity',json(` + policy + `))`, false: `jsonb_set(value,'{session_affinity}',` + policy + `)`}[f.s.SQLite]
	publishChange(t, f.s, `UPDATE system_settings SET value=`+expr+`,updated_at=ag_now() WHERE setting_key='forwarding_policy'`)
}

func TestSessionFlowOpenCode(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	f.affinity(t)
	publishChange(t, f.s, flowDisableB)
	h := http.Header{"User-Agent": {"OpenCode/latest/2.6.7/cli"}, "X-OpenCode-Session-Id": {"parent"}, "X-OpenCode-Session": {"parent"}, "X-Session-Id": {"parent"}, "X-Session-Affinity": {"parent"}}
	f.sent(t, flowMain, h, "A")
	publishChange(t, f.s, flowEnableB)
	h["X-OpenCode-Session-Id"] = []string{"fork"}
	f.sent(t, flowMain, h, "B")
	delete(h, "X-OpenCode-Session-Id")
	f.sent(t, flowMain, h, "B")
	f.rows(t, "parity:A:true:1", "parity:B:false:1")
}

func TestSessionFlowOldLock(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	f.affinity(t)
	h := http.Header{"Session-Id": {"locked"}}
	f.sent(t, flowChat, h, "A")
	f.sent(t, flowMain, h, "A")
	if cleared := f.s.Affinity(true, "").(map[string]any)["cleared_entries"]; cleared != 1 {
		t.Fatal(cleared)
	}
	f.sent(t, flowMain, h, "A")
	publishChange(t, f.s, `UPDATE upstream_channels SET lock_session=FALSE,updated_at=ag_now() WHERE name='A'`)
	f.sent(t, flowMain, h, "A")
	setPrice(t, f.s, "3")
	f.post(t, flowMain, h, 200, "")
	f.settle(t, "A", .014)
	f.rows(t, "parity:A:true:5")
	publishChange(t, f.s, `DELETE FROM model_capability_candidates WHERE upstream_model='A' AND tier_id IN (SELECT id FROM model_capability_tiers WHERE priority=2)`)
	f.post(t, flowAlt, h, 409, flowLocked)
	f.post(t, `{"model":"missing"}`, h, 409, flowLocked)
	publishChange(t, f.s, `UPDATE upstream_channels SET enabled=FALSE,updated_at=ag_now() WHERE name='A'`)
	f.post(t, flowMain, h, 409, flowLocked)
	publishChange(t, f.s, `UPDATE upstream_channels SET enabled=TRUE,updated_at=ag_now() WHERE name='A';`+flowOnlyB)
	f.post(t, flowMain, h, 409, flowLocked)
	f.rows(t, "parity:A:true:5")
}

func TestSessionFlowCooldown(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"Session-Id": {"locked"}}
	publishChange(t, f.s, flowDisableB)
	f.sent(t, flowMain, h, "A")
	snap := f.s.Runtime.Current()
	cfg := snap.Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 1, 60
	lease := f.s.State.Pick(snap.Routes[[2]string{"responses", "client-model"}], snap.Authenticate("local-parity-only"), nil, routing.Preference{HasSession: true})
	if lease == nil || lease.Model != "A" {
		t.Fatal(lease)
	}
	lease.ExecutionFailed(&cfg)
	lease.Release()
	publishChange(t, f.s, flowEnableB)
	if f.s.Load().Routing.Cooling != 1 {
		t.Fatal(f.s.Load().Routing)
	}
	f.post(t, flowMain, h, 409, flowLocked)
	f.sent(t, flowMain, http.Header{"Session-Id": {"new"}}, "B")
	f.rows(t, "parity:A:true:1", "parity:B:false:1")
}

func TestSessionFlowRecreated(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	h := http.Header{"Session-Id": {"original"}}
	f.sent(t, flowChat, h, "A")
	publishChange(t, f.s, fmt.Sprintf(`UPDATE upstream_channels SET enabled=FALSE,deleted_at=ag_now(),updated_at=ag_now() WHERE name='A';
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled,lock_session)
 SELECT '%[1]s',group_id,access_id,credential_id,name,TRUE,TRUE FROM upstream_channels WHERE name='A';
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models)
 SELECT '%[2]s','%[1]s',operation,TRUE,available_models FROM channel_capabilities WHERE operation='chat_completion' AND channel_id=(SELECT id FROM upstream_channels WHERE deleted_at IS NOT NULL);
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) VALUES('%[2]s','replacement',ag_now(),'%[1]s','%[2]s');
 UPDATE model_capability_candidates SET capability_id='%[2]s' WHERE operation='chat_completion' AND upstream_model='A'`, uuid.NewString(), uuid.NewString()))
	f.post(t, flowChat, h, 409, flowLocked)
	f.sent(t, flowChat, http.Header{"Session-Id": {"new"}}, "A")
	f.rows(t, "parity:A:true:1", "parity:deleted:true:1")
}
