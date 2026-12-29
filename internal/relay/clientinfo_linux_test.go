package relay_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/oai404iao/ai_gateway/internal/account"
	"github.com/oai404iao/ai_gateway/internal/report"
)

func TestClientSessionHTTP(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	mock := up.server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gateway-Client") != "" || r.Header.Get("X-OpenCode-Session-Id") != "" || r.Header.Get("X-Session-Id") != "cache" {
			t.Error("client identification changed the forwarding allowlist")
		}
		up.ServeHTTP(w, r)
	}))
	s := poolService(t, mock.URL)
	h := s.Handler()
	t.Cleanup(s.Close)
	request := func(body string) *http.Request {
		r := inputRequest(strings.NewReader(body))
		r.Header.Set("X-Gateway-Client", "opencode")
		r.Header.Set("X-OpenCode-Session-Id", "private,invalid")
		r.Header.Set("X-Session-Id", "cache")
		return r
	}
	const valid = `{"model":"client-model"}`
	for _, tc := range []struct{ body, code string }{
		{`{"model":false}`, "invalid_request"},
		{`{"model":"client-model","service_tier":"unsupported"}`, "unsupported_service_tier"},
		{valid, "invalid_session_id"},
	} {
		w := inputPost(h, request(tc.body))
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("want %s; got %d %s", tc.code, w.Code, w.Body)
		}
	}
	if up.calls.Load() != 0 || s.Load().Routed != 0 {
		t.Fatalf("rejections routed=%d sent=%d", s.Load().Routed, up.calls.Load())
	}
	r := request(valid)
	r.Header.Set("X-OpenCode-Session-Id", "private")
	w := inputPost(h, r)
	check(t, s.Drain(t.Context()))
	if w.Code != 200 || up.calls.Load() != 1 {
		t.Fatal(w.Code, w.Body, up.calls.Load())
	}
	var total, matched int
	check(t, s.DB.QueryRow(`SELECT count(*),count(*) FILTER(WHERE client_kind='opencode' AND session_source='x-opencode-session-id' AND session_id='private') FROM request_logs`).Scan(&total, &matched))
	if total != 1 || matched != 1 {
		t.Fatalf("logs=%d, matching validated header=%d", total, matched)
	}
}

func TestClientSessionWS(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, publicationService)
	c, _, err := websocket.Dial(f.ctx, "ws://"+f.gateway+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer local-parity-only"}, "Originator": {"codex_cli_rs"}, "Session-Id": {"cache"},
	}})
	check(t, err)
	defer c.CloseNow()
	const create = `{"type":"response.create","model":"client-model","client_metadata":{"session_id":"invalid,id"}}`
	check(t, c.Write(f.ctx, websocket.MessageText, []byte(create)))
	var reply wsReply
	check(t, wsjson.Read(f.ctx, c, &reply))
	if reply.Status != 400 || reply.Error.Code != "invalid_session_id" || f.handshakes.Load() != 0 || f.creates.Load() != 0 {
		t.Fatalf("reply=%+v handshakes=%d creates=%d", reply, f.handshakes.Load(), f.creates.Load())
	}
}

func TestClientSessionRequestLogs(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := poolService(t, up.server(t, &up).URL)
	var log bytes.Buffer
	s.ProxyLog = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := s.Handler()
	t.Cleanup(s.Close)
	a, token := loginAdmin(t, s)
	publishChange(t, s, `UPDATE api_keys SET user_id=(SELECT id FROM users WHERE role='admin'),updated_at=ag_now()`)
	console := http.NewServeMux()
	account.Register(console, s.DB, s.SQLite, a)
	report.Register(console, s.DB, s.SQLite, a)

	id := strings.Repeat("Root", 128)
	r := inputRequest(strings.NewReader(`{"model":"client-model","client_metadata":{"session_id":"` + id + `"}}`))
	r.Header.Set("Originator", "codex_cli_rs")
	r.Header.Set("Session-Id", "cache-override")
	checkSessionReply(t, inputPost(h, r), 200, "")
	check(t, s.Drain(t.Context()))
	if strings.Contains(log.String(), id) {
		t.Fatal("session ID in proxy log")
	}
	var requestID string
	check(t, s.DB.QueryRow(`SELECT id FROM request_logs`).Scan(&requestID))
	for _, path := range []string{"me/request-logs", "me/request-logs/" + requestID, "request-logs", "request-logs/" + requestID} {
		get := httptest.NewRequest("GET", "/console/v1/"+path, nil)
		get.Header.Set("Authorization", "Bearer "+token)
		w := inputPost(console, get)
		for _, field := range []string{`"client_kind":"codex"`, `"session_source":"client_metadata.session_id"`, `"session_id":"` + id + `"`} {
			if w.Code != 200 || !strings.Contains(w.Body.String(), field) {
				t.Fatalf("%s: status %d, missing %s", path, w.Code, field)
			}
		}
	}
}

func TestConflictingClientsInvalidSessionHTTP(t *testing.T) {
	t.Parallel()
	var up numberedUpstream
	up.token.Store("local-mock-only")
	s := poolService(t, up.server(t, &up).URL)
	h := s.Handler()
	t.Cleanup(s.Close)
	r := inputRequest(strings.NewReader(`{"model":"client-model"}`))
	r.Header.Set("User-Agent", "omp/19.8.15")
	r.Header.Set("X-Gateway-Client", "codex")
	r.Header.Set("Session-Id", "a,b")
	w := inputPost(h, r)
	check(t, s.Drain(t.Context()))
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"invalid_session_id"`) || up.calls.Load() != 0 {
		t.Fatalf("status=%d body=%s sent=%d", w.Code, w.Body, up.calls.Load())
	}
}

func TestClientVersionOnlyChangesPresentation(t *testing.T) {
	t.Parallel()
	s := poolService(t, "http://127.0.0.1:9")
	var log bytes.Buffer
	s.ProxyLog = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := s.Handler()
	t.Cleanup(s.Close)
	r := httptest.NewRequest("GET", "/v1/models?client_version=1", nil)
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("User-Agent", "sdk/1 (codex_cli_rs/1)")
	r.Header.Set("Session-Id", "not,used")
	w := inputPost(h, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"models":`) || !strings.Contains(log.String(), "client_kind=other") {
		t.Fatal(w.Code, w.Body, log.String())
	}
}
