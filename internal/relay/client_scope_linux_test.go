package relay_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func clientModels(h http.Handler, ua string) string {
	r := httptest.NewRequest("GET", "/v1/models?client_version=1", nil)
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("User-Agent", ua)
	return inputPost(h, r).Body.String()
}

func TestClientScopeHTTP(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := publicationService(t, up.server(t, &up).URL)
	h := s.Handler()
	t.Cleanup(s.Close)
	read := lifecycleReader(t, s)
	post := func(ua string, status int, calls int32) {
		t.Helper()
		r := inputRequest(strings.NewReader(`{"model":"client-model"}`))
		r.Header.Set("User-Agent", ua)
		w := inputPost(h, r)
		if w.Code != status || up.calls.Load() != calls {
			t.Fatalf("%s: status=%d body=%s calls=%d", ua, w.Code, w.Body, up.calls.Load())
		}
	}
	publishChange(t, s, `UPDATE upstream_channels SET allowed_clients='["codex","omp"]',updated_at=ag_now()`)
	const sdk = "sdk/1 (codex_cli_rs/1)"
	if got := clientModels(h, sdk); got != `{"object":"list","data":[],"models":[]}` {
		t.Fatalf("client_version exposed a restricted model: %s", got)
	}
	post(sdk, 404, 0)
	life := read()
	if life["client_kind"] != "other" || life["session_source"] != "none" || life["excluded"].(map[string]any)["client_not_allowed"] != float64(1) || len(life["attempts"].([]any)) != 0 {
		t.Fatal(life)
	}
	post("codex_cli_rs/1", 200, 1)
	post("omp/1", 200, 2)
	publishChange(t, s, `UPDATE upstream_channels SET allowed_clients='["other"]',updated_at=ag_now()`)
	post("codex_cli_rs/1 omp/1", 404, 2)
	post("pi/1", 404, 2)
	post(sdk, 200, 3)
	publishChange(t, s, `UPDATE api_keys SET allowed_group_ids='[]',updated_at=ag_now()`)
	post(sdk, 404, 3)
	check(t, s.Drain(t.Context()))
}

func TestClientScopeWS(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, publicationService)
	f.turn(t, "", 1, 1, .006)
	retryBackup(t, f.s)
	publishChange(t, f.s, `UPDATE upstream_channels SET allowed_clients='["codex"]',updated_at=ag_now() WHERE name='parity'`)
	f.missing(t, "resp1")
	if got := f.send(t, ""); got.Error.Code != "websocket_unavailable" || f.handshakes.Load() != 1 || f.creates.Load() != 1 || f.s.Load().WebSocket.Idle != 0 {
		t.Fatalf("old connection: %+v handshakes=%d creates=%d pool=%+v", got, f.handshakes.Load(), f.creates.Load(), f.s.Load().WebSocket)
	}
	_, res, err := websocket.Dial(f.ctx, "ws://"+f.gateway+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer local-parity-only"}, "User-Agent": {"pi/1"},
	}})
	if err == nil || res == nil || res.StatusCode != 426 || f.handshakes.Load() != 1 {
		t.Fatalf("upgrade: %v, %v, handshakes=%d", res, err, f.handshakes.Load())
	}
	check(t, f.s.Drain(f.ctx))
}

func TestClientScopeModels(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:9")
	h := s.Handler()
	t.Cleanup(s.Close)
	retryBackup(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET enabled=FALSE,allowed_clients='["codex"]',updated_at=ag_now() WHERE name='parity';
 UPDATE models SET advanced_billing='{"client_capabilities":{"prefer_websockets":true}}',updated_at=ag_now()`)
	if got := clientModels(h, "pi/1"); !strings.Contains(got, `"prefer_websockets":false`) {
		t.Fatalf("HTTP-only access: %s", got)
	}
	if got := clientModels(h, "codex_cli_rs/1"); !strings.Contains(got, `"prefer_websockets":true`) {
		t.Fatalf("disabled but listed WS: %s", got)
	}
}

func TestClientScopeAffinityAndRetry(t *testing.T) {
	t.Parallel()
	var restricted, public atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch in.Model {
		case "upstream-alias":
			restricted.Add(1)
			io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
		case "public":
			public.Add(1)
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"code":"busy"}}`)
		default:
			t.Errorf("unexpected model %q", in.Model)
		}
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	retryBackup(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET allowed_clients='["codex"]',updated_at=ag_now() WHERE name='parity';
 UPDATE model_capability_candidates SET upstream_model='public' WHERE capability_id=(SELECT id FROM upstream_channels WHERE name='1')`)
	policy, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":100,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"json_pointer","pointer":"/prompt_cache_key"}]}]}`))
	check(t, err)
	s.Runtime.Current().Settings.Affinity = policy
	h := s.Handler()
	post := func(ua string) *httptest.ResponseRecorder {
		r := inputRequest(strings.NewReader(`{"model":"client-model","prompt_cache_key":"shared"}`))
		r.Header.Set("User-Agent", ua)
		return inputPost(h, r)
	}
	if w := post("codex_cli_rs/1"); w.Code != 200 || s.Load().Affinity != 1 || restricted.Load() != 1 {
		t.Fatalf("cache seed: %d %s entries=%d calls=%d", w.Code, w.Body, s.Load().Affinity, restricted.Load())
	}
	w := post("pi/1")
	check(t, s.Drain(t.Context()))
	if w.Code != 503 || w.Body.String() != `{"error":{"code":"busy"}}` || public.Load() != 1 || restricted.Load() != 1 {
		t.Fatalf("cache hit and retry: %d %s public=%d restricted=%d", w.Code, w.Body, public.Load(), restricted.Load())
	}
}

func TestClientScopeRevokeAfterIntent(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(b)
	h := s.Handler()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postPermit(h) }()
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	func() {
		defer close(b.resume)
		publishChange(t, s, `UPDATE upstream_channels SET allowed_clients='["pi"]',updated_at=ag_now()`)
	}()
	w := <-done
	check(t, s.Drain(t.Context()))
	var receipts, intents int
	check(t, s.DB.QueryRow(`SELECT count(*),(SELECT count(*) FROM request_intents) FROM request_metering_facts m JOIN request_settlements s ON m.id=s.request_id WHERE m.upstream_outcome='not_started' AND CAST(s.cost_amount AS REAL)=0`).Scan(&receipts, &intents))
	if w.Code != 404 || calls.Load() != 0 || receipts != 1 || intents != 0 || s.Load().Routing.Cooling != 0 {
		t.Fatalf("status=%d calls=%d receipts=%d intents=%d routing=%+v", w.Code, calls.Load(), receipts, intents, s.Load().Routing)
	}
}

func TestClientScopeInvalidPublication(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := publicationService(t, up.server(t, &up).URL)
	h := s.Handler()
	t.Cleanup(s.Close)
	ctx := routing.WithRuntime(t.Context(), s.Runtime)
	now := map[bool]string{true: "ag_now()", false: "now()"}[s.SQLite]
	_, err := routing.ExecChange(ctx, s.DB, s.SQLite, `UPDATE upstream_channels SET allowed_clients='["unknown"]',updated_at=`+now)
	if !errors.Is(err, routing.ErrPending) || !errors.Is(err, routing.ErrInvalidConfig) || s.Runtime.View() != nil {
		t.Fatalf("invalid publication: %v status=%+v", err, s.Runtime.Status())
	}
	w := postPermit(h)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "configuration_unavailable") || up.calls.Load() != 0 {
		t.Fatal(w.Code, w.Body, up.calls.Load())
	}
}
