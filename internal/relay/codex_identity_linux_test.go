package relay_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

const (
	codexRealSession   = "191c9b3e-ed80-41e0-a0ab-083daee44f71"
	codexRealThread    = "81ca0f9d-66b1-4e4d-8431-1a054205be8b"
	codexPeriodSession = "be366571-b27b-4fc6-8332-1e666258ceca"
	codexPeriodThread  = "dfcb4697-0d15-48f9-9918-e22bf3222017"
	codexNextSession   = "95aa50ac-f43c-4ffe-aa6b-564e8555543f"
	codexNextThread    = "8cb69e5b-9f44-4787-bd51-3f24cd353d24"
)

func codexIdentityService(t *testing.T, base string) *relay.Service {
	t.Helper()
	return fixtureServiceIDs(t, t.Context(), base, "codex", `{"account_id":"mock-account"}`, true, nil, fixtureIDs{
		key:        "11111111-1111-4111-8111-111111111111",
		channel:    "22222222-2222-4222-8222-222222222222",
		credential: "33333333-3333-4333-8333-333333333333",
	})
}

type identityWire struct {
	header http.Header
	body   string
}

func identityPeer(t *testing.T) (*relay.Service, func(http.Header, string) identityWire) {
	t.Helper()
	seen := make(chan identityWire, 1)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		seen <- identityWire{r.Header.Clone(), string(b)}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":4,"output_tokens":1}}}`+"\n\n")
	}))
	t.Cleanup(peer.Close)
	s := codexIdentityService(t, peer.URL)
	t.Cleanup(s.Close)
	h := s.Handler()
	return s, func(headers http.Header, extra string) identityWire {
		t.Helper()
		r := inputRequest(strings.NewReader(`{"model":"client-model","stream":true,"input":"Hello","metadata":{"label":"demo"},` + extra + `}`))
		for k, v := range headers {
			r.Header[http.CanonicalHeaderKey(k)] = v
		}
		checkSessionReply(t, inputPost(h, r), 200, "response.completed")
		check(t, s.Drain(t.Context()))
		got := <-seen
		got.header.Del("Authorization")
		t.Logf("upstream header=%v body=%s", got.header, got.body)
		return got
	}
}

func (wire identityWire) check(t *testing.T, session, thread, window, request, root, turn string) {
	t.Helper()
	for k, v := range map[string]string{"Session-Id": session, "Thread-Id": thread, "X-Codex-Window-Id": window, "X-Client-Request-Id": request} {
		if wire.header.Get(k) != v {
			t.Fatalf("%s=%q want %q", k, wire.header.Get(k), v)
		}
	}
	var b struct {
		Cache  string         `json:"prompt_cache_key"`
		Client map[string]any `json:"client_metadata"`
	}
	check(t, json.Unmarshal([]byte(wire.body), &b))
	cm := b.Client
	if cm["x-codex-installation-id"] != "20c62a74-ec39-4632-a2e8-f4cb6f950bd0" || b.Cache != session || cm["session_id"] != root || cm["thread_id"] != thread || cm["turn_id"] != turn || cm["x-codex-window-id"] != window {
		t.Fatal(wire.body)
	}
	nested, _ := cm["x-codex-turn-metadata"].(string)
	for _, raw := range []string{wire.header.Get("X-Codex-Turn-Metadata"), nested} {
		var item map[string]any
		check(t, json.Unmarshal([]byte(raw), &item))
		if item["session_id"] != root || item["thread_id"] != thread || item["turn_id"] != turn || item["window_id"] != window || item["installation_id"] != cm["x-codex-installation-id"] {
			t.Fatal(item)
		}
	}
}

func (wire identityWire) derived(t *testing.T, session, thread string) string {
	t.Helper()
	var turn struct {
		ID string `json:"turn_id"`
	}
	check(t, json.Unmarshal([]byte(wire.header.Get("X-Codex-Turn-Metadata")), &turn))
	check(t, uuid.Validate(turn.ID))
	wire.check(t, session, thread, thread+":0", thread, session, turn.ID)
	return turn.ID
}

const enableCodexFilter = `UPDATE upstream_channels SET filter_client_metadata=TRUE,updated_at=ag_now()`

func (wire identityWire) checkFiltered(t *testing.T) {
	t.Helper()
	for _, name := range []string{"Traceparent", "Tracestate", "Baggage", "X-ResponsesAPI-Include-Timing-Metrics", "X-Stainless-Os"} {
		if len(wire.header.Values(name)) != 0 {
			t.Fatal(name)
		}
	}
	for _, marker := range []string{"private", "foreign-", "local_tag", "debug_tag"} {
		if strings.Contains(wire.body+wire.header.Get("X-Codex-Turn-Metadata"), marker) {
			t.Fatal(marker)
		}
	}
}

func TestCodexNativeIdentity(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, `UPDATE upstream_channels SET upstream_user_agent='channel/1',updated_at=ag_now()`)
	h := http.Header{
		"User-Agent": {"codex_cli_rs/1.0"}, "Session-Id": {"cache-A"}, "Thread-Id": {"thread-A"},
		"X-Client-Request-Id": {"request-A"}, "X-Codex-Window-Id": {"thread-A:2"},
		"X-Codex-Turn-Metadata": {`{"session_id":"root-A","thread_id":"thread-A","turn_id":"turn-A","window_id":"thread-A:2","local_tag":"private"}`},
		"Traceparent":           {"trace"}, "Baggage": {"team=demo"}}
	const body = `"prompt_cache_key":"cache-A","client_metadata":{"session_id":"root-A","thread_id":"thread-A","turn_id":"turn-A","x-openai-subagent":"worker","debug_tag":"private","x-codex-turn-metadata":"{\"session_id\":\"root-A\",\"turn_id\":\"turn-A\",\"local_tag\":\"private\",\"context_window_id\":\"context-A\"}"}`
	wire := post(h, body)
	checkUserAgent(t, wire.header, "codex_cli_rs/0.146.0")
	wire.check(t, "cache-A", "thread-A", "thread-A:2", "request-A", "root-A", "turn-A")
	if wire.header.Get("Traceparent") != "trace" || wire.header.Get("Baggage") != "team=demo" || !strings.Contains(wire.header.Get("X-Codex-Turn-Metadata"), "local_tag") || !strings.Contains(wire.body, "debug_tag") || !strings.Contains(wire.body, "local_tag") {
		t.Fatal("missing native extension")
	}
	publishChange(t, s, enableCodexFilter+`; INSERT INTO provider_settings(provider_kind,schema_version,settings_value)
 VALUES('codex',1,'{"workspace_path":"/fixture","git_remote_url":"https://example.test/project","originator":"fixture","client_version":"2.0","user_agent":"dedicated/2"}')`)
	h.Add("Baggage", "private")
	h.Set("X-Codex-Turn-State", "state")
	h.Set("X-OpenAI-Internal-Codex-Responses-Lite", "TRUE")
	h.Set("X-ResponsesAPI-Include-Timing-Metrics", "private")
	clean := post(h, body)
	checkUserAgent(t, clean.header, "dedicated/2")
	if clean.header.Get("Originator") != "fixture" || clean.header.Get("Version") != "2.0" {
		t.Fatal("Codex identity did not follow provider settings")
	}
	clean.check(t, "cache-A", "thread-A", "thread-A:2", "request-A", "root-A", "turn-A")
	clean.checkFiltered(t)
	if !strings.Contains(clean.body, "context-A") || strings.Contains(clean.header.Get("X-Codex-Turn-Metadata"), "context-A") || !strings.Contains(clean.body, `"x-openai-subagent":"worker"`) || clean.header.Get("X-OpenAI-Internal-Codex-Responses-Lite") != "true" || clean.header.Get("X-Codex-Turn-State") != "state" {
		t.Fatal("native protocol fields changed")
	}
	h.Set("Thread-Id", "thread-B")
	h.Del("X-Codex-Window-Id")
	h.Del("X-Codex-Turn-Metadata")
	h.Del("X-Client-Request-Id")
	sibling := post(h, `"client_metadata":{"session_id":"root-A","turn_id":"turn-B"}`)
	sibling.check(t, "cache-A", "thread-B", "thread-B:0", "thread-B", "root-A", "turn-B")
	var revision int
	check(t, s.DB.QueryRow(`SELECT revision FROM session_channel_bindings WHERE (SELECT COUNT(*) FROM session_channel_bindings)=1`).Scan(&revision))
	if revision != 3 {
		t.Fatalf("root binding revision=%d", revision)
	}
}

func TestCodexDerivedIdentity(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	var clock atomic.Int64
	clock.Store(604799)
	s.SetSessionClockForTest(&clock)
	h := http.Header{
		"User-Agent": {"opencode/2.6.7"}, "X-OpenCode-Session-Id": {"ses_B"}, "X-Session-Id": {"parent-B"},
		"X-Client-Request-Id": {"request-B"}, "Thread-Id": {"foreign-T"}, "X-Codex-Window-Id": {"foreign-W"},
		"X-Codex-Turn-Metadata": {`{"session_id":"foreign-B","turn_id":"foreign-R","parent_thread_id":"foreign-P","local_tag":"private"}`},
		"Traceparent":           {"trace"}}
	const body = `"prompt_cache_key":"parent-B","client_metadata":{"session_id":"foreign-B","thread_id":"foreign-T","turn_id":"foreign-R","originator":"foreign-O","debug_tag":"private","x-codex-turn-metadata":"{\"session_id\":\"foreign-B\",\"context_window_id\":\"foreign-C\",\"local_tag\":\"private\"}"}`
	wire := post(h, body)
	first := wire.derived(t, codexRealSession, codexRealThread)
	if strings.Contains(wire.body+wire.header.Get("X-Codex-Turn-Metadata"), "foreign-") || wire.header.Get("Traceparent") != "trace" || !strings.Contains(wire.header.Get("X-Codex-Turn-Metadata"), "local_tag") || !strings.Contains(wire.body, "debug_tag") || !strings.Contains(wire.body, "local_tag") {
		t.Fatal("wrong extension policy")
	}
	const cache = `"prompt_cache_key":"cache-only-C"`
	before := post(http.Header{"X-Client-Request-Id": {"request-C"}}, cache).derived(t, codexPeriodSession, codexPeriodThread)
	again := post(http.Header{"User-Agent": {"omp/1"}}, cache).derived(t, codexPeriodSession, codexPeriodThread)
	clock.Store(604800)
	post(nil, cache).derived(t, codexNextSession, codexNextThread)
	next := post(http.Header{"X-Session-Id": {"ses_B"}}, body).derived(t, codexRealSession, codexRealThread)
	if first == next || before == again {
		t.Fatal("turn reused across requests")
	}
	publishChange(t, s, enableCodexFilter)
	clean := post(h, body)
	clean.derived(t, codexRealSession, codexRealThread)
	clean.checkFiltered(t)
	post(nil, cache).derived(t, codexNextSession, codexNextThread)
	clock.Store(604799)
	post(nil, cache).derived(t, codexPeriodSession, codexPeriodThread)
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM session_channel_bindings`).Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
}

func TestCodexWindowContinuation(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, codexIdentityService)
	var clock atomic.Int64
	clock.Store(1209599)
	f.s.SetSessionClockForTest(&clock)
	first := f.turn(t, "", 1, 1, .006)
	clock.Store(1209600)
	cont := f.turn(t, "resp1", 1, 2, .006)
	f.connect(t)
	next := f.turn(t, "", 2, 3, .006)
	for _, frame := range []wsCreate{first, cont, next} {
		if frame.CacheKey != frame.header.Get("Session-Id") || frame.Metadata.Session != frame.CacheKey || frame.Metadata.Turn != frame.intent {
			t.Fatalf("bad WS create session=%s turn=%s", frame.Metadata.Session, frame.Metadata.Turn)
		}
	}
	f.missing(t, "unknown")
	if first.header.Get("Session-Id") != codexNextSession || next.header.Get("Session-Id") == codexNextSession || cont.header.Get("Session-Id") != codexNextSession || strings.Contains(first.header.Get("X-Codex-Turn-Metadata"), `"turn_id"`) {
		t.Fatal("wrong WS identity")
	}
}

func TestCodexIdentityBeforeRename(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, `UPDATE channel_capabilities SET updated_at=ag_now(),override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"Session-Id":"X-Codex-Turn-State","X-Client-Request-Id":"X-Codex-Beta-Features"},"set":{"Thread-Id":"forced"}},"request_json":[{"op":"add","path":"/prompt_cache_key","value":"forced"}]}' WHERE operation='responses'`)
	wire := post(http.Header{"Session-Id": {"ses_B"},
		"X-Client-Request-Id": {"request-B"}}, `"prompt_cache_key":"raw"`)
	wire.derived(t, codexRealSession, codexRealThread)
	if wire.header.Get("X-Codex-Turn-State") != "" || wire.header.Get("X-Codex-Beta-Features") != "" {
		t.Fatal("rename transferred a client identity")
	}
}

func TestCodexTurnHeaderRename(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, enableCodexFilter)
	publishChange(t, s, `UPDATE channel_capabilities SET updated_at=ag_now(),override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"X-Codex-Turn-State":"X-Codex-Turn-Metadata"}}}' WHERE operation='responses'`)
	const state = `{"turn_id":"turn-A","context_window_id":"context-A","local_tag":"private-header"}`
	const body = `"store":false`
	other := post(http.Header{"X-Session-Id": {"ses_B"}, "X-Codex-Turn-State": {state}}, body)
	other.derived(t, codexRealSession, codexRealThread)
	other.checkFiltered(t)
	native := post(http.Header{"User-Agent": {"codex_cli_rs/1.0"}, "Session-Id": {"cache-A"}, "X-Codex-Turn-State": {state}}, body)
	native.checkFiltered(t)
	if !strings.Contains(native.header.Get("X-Codex-Turn-Metadata"), `"context_window_id":"context-A"`) {
		t.Fatal("lost native context")
	}
	publishChange(t, s, `UPDATE channel_capabilities SET updated_at=ag_now(),override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"set":{"X-Codex-Turn-Metadata":"{\"local_tag\":\"channel\"}"}}}' WHERE operation='responses'`)
	fixed := post(http.Header{"X-Session-Id": {"ses_B"}}, body)
	if !strings.Contains(fixed.header.Get("X-Codex-Turn-Metadata"), `"local_tag":"channel"`) {
		t.Fatal("lost channel constant")
	}
}

func TestCodexTurnStateRoundTrip(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, enableCodexFilter)
	publishChange(t, s, `INSERT INTO config_templates (id,name,document) VALUES (ag_md5_uuid('template'),'turn',
		'{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"X-Codex-Turn-State":"X-Codex-Turn-Metadata"}}}')`)
	publishChange(t, s, `UPDATE channel_capabilities SET updated_at=ag_now(),config_template_id=ag_md5_uuid('template'),
		override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"X-Codex-Turn-Metadata":"X-Codex-Turn-State"}}}' WHERE operation='responses'`)
	h := http.Header{"User-Agent": {"codex_cli_rs/1.0"}, "Session-Id": {"cache"}, "X-Codex-Turn-State": {"state-A"}}
	wire := post(h, `"client_metadata":{"turn_id":"round-A"}`)
	if got := wire.header.Get("X-Codex-Turn-State"); got != "state-A" {
		t.Fatalf("X-Codex-Turn-State=%q, want state-A", got)
	}
}

func TestCodexNativeHTTPTurn(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, `UPDATE channel_capabilities SET updated_at=ag_now(),override_document='{"version":2,"api_format":"open_ai_responses","request_json":[{"op":"replace","path":"/client_metadata/turn_id","value":"override"}]}' WHERE operation='responses'`)
	h := http.Header{"User-Agent": {"codex_cli_rs/1.0"}, "Session-Id": {"cache"}, "Thread-Id": {"child"},
		"X-Codex-Turn-Metadata": {`{"session_id":"root","turn_id":"header"}`}}
	const body = `"client_metadata":{"session_id":"root","turn_id":"header","x-codex-turn-metadata":"{\"turn_id\":\"nested\"}"}`
	post(h, body).check(t, "cache", "child", "child:0", "child", "root", "header")
	publishChange(t, s, enableCodexFilter)
	h.Del("X-Codex-Turn-Metadata")
	post(h, body).check(t, "cache", "child", "child:0", "child", "root", "override")
}

func TestCodexHeaderTier(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	h := http.Header{"OpenAI-Service-Tier": {"default"}}
	const hint = "X-Codex-Routing-Hint"
	const body = `"store":false`
	wire := post(h, body)
	if wire.header.Get(hint) != "model=wire-model;tier=default" || strings.Contains(wire.body, "service_tier") {
		t.Fatalf("header tier: %s", wire.header.Get(hint))
	}
	publishChange(t, s, enableCodexFilter)
	if post(h, body).header.Get(hint) != "model=wire-model;tier=default" || post(nil, body).header.Get(hint) != "model=wire-model" {
		t.Fatal("lost explicit tier or filled pricing default")
	}
	h.Set("OpenAI-Service-Tier", "conflicting")
	if post(h, `"service_tier":"auto"`).header.Get(hint) != "model=wire-model;tier=auto" {
		t.Fatal("body tier did not win")
	}
}

func TestCodexFilteredWS(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	seen := make(chan identityWire, 1)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		_, raw, err := c.Read(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		seen <- identityWire{r.Header.Clone(), string(raw)}
		if err = c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}}`)); err != nil {
			t.Error(err)
		}
	}))
	defer peer.Close()
	s := codexIdentityService(t, peer.URL)
	publishChange(t, s, enableCodexFilter)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	defer s.Close()
	const beta = "responses_websockets=2026-02-06"
	h := http.Header{"Authorization": {"Bearer local-parity-only"}, "X-Session-Id": {"ses_B"}, "Openai-Beta": {"private," + beta},
		"X-Codex-Turn-Metadata": {`{"turn_id":"foreign-R"}`}, "Baggage": {"private"}}
	c, _, err := websocket.Dial(ctx, "ws://"+gateway.Listener.Addr().String()+"/v1/responses", &websocket.DialOptions{HTTPHeader: h})
	check(t, err)
	defer c.CloseNow()
	check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","client_metadata":{"turn_id":"foreign-R","debug_tag":"private","x-codex-turn-state":"state","ws_request_header_x_openai_internal_codex_responses_lite":"TRUE"}}`)))
	_, reply, err := c.Read(ctx)
	check(t, err)
	if !strings.Contains(string(reply), "response.completed") {
		t.Fatal(string(reply))
	}
	wire := <-seen
	wire.checkFiltered(t)
	if wire.header.Get("Session-Id") != codexRealSession || wire.header.Get("Thread-Id") != codexRealThread || wire.header.Get("OpenAI-Beta") != beta || wire.header.Get("X-OpenAI-Internal-Codex-Responses-Lite") != "" || strings.Contains(wire.header.Get("X-Codex-Turn-Metadata"), `"turn_id"`) {
		t.Fatal("wrong WS handshake")
	}
	if !strings.Contains(wire.body, `"ws_request_header_x_openai_internal_codex_responses_lite":"true"`) || !strings.Contains(wire.body, `"x-codex-turn-state":"state"`) || !strings.Contains(wire.body, codexRealSession) {
		t.Fatal(wire.body)
	}
}

func TestCodexFilterPricing(t *testing.T) {
	t.Parallel()
	s, post := identityPeer(t)
	publishChange(t, s, `UPDATE models SET advanced_billing='{"request_multipliers":[{"json_pointer":"/client_metadata/debug_tag","value":"private","multiplier":2},{"json_pointer":"/prompt_cache_key","value":"191c9b3e-ed80-41e0-a0ab-083daee44f71","multiplier":3}]}',updated_at=ag_now()`)
	h := http.Header{"X-Session-Id": {"ses_B"}}
	const body = `"client_metadata":{"debug_tag":"private"},"tools":[{"parameters":{"properties":{"user":{"minimum":9007199254740993}}}}]`
	post(h, body).derived(t, codexRealSession, codexRealThread)
	sessionReceipts(t, s, 1, .012)
	publishChange(t, s, enableCodexFilter)
	wire := post(h, body)
	turn := wire.derived(t, codexRealSession, codexRealThread)
	wire.checkFiltered(t)
	if !strings.Contains(wire.body, `"user":{"minimum":9007199254740993}`) {
		t.Fatal(wire.body)
	}
	var cost string
	check(t, s.DB.QueryRow(`SELECT cost_amount FROM request_settlements WHERE request_id=$1`, turn).Scan(&cost))
	if cost != "0.006" {
		t.Fatalf("filtered request cost=%s", cost)
	}
}
