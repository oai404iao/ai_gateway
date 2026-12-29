package relay_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const enableFilter = `UPDATE upstream_channels SET filter_client_metadata=TRUE,updated_at=ag_now()`

const metadataBody = `{"model":"client-model","input":"hello","client_metadata":{"session_id":"root-A"},"prompt_cache_key":"cache-A","user":"private-user","metadata":{"plan":"gold"},"safety_identifier":"safety","tools":[{"parameters":{"properties":{"user":{"minimum":9007199254740993}}}}]}`

func metadataRequest() *http.Request {
	r := inputRequest(strings.NewReader(metadataBody))
	r.URL.RawQuery = "trace_id=visible"
	r.Header.Set("Session-Id", "cache-A")
	r.Header.Set("Thread_Id", "private-thread")
	r.Header.Set("User-Agent", "codex_cli_rs/1.0")
	r.Header.Set("Traceparent", "private-trace")
	r.Header.Add("Baggage", "private-1")
	r.Header.Add("Baggage", "private-2")
	r.Header.Set("X-Stainless-Os", "private-sdk")
	r.Header.Set("Idempotency-Key", "keep")
	return r
}

type metadataWire struct {
	h           http.Header
	body, query string
}

func readMetadata(t *testing.T, r *http.Request) metadataWire {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
	}
	h := r.Header.Clone()
	h.Del("Authorization")
	t.Logf("peer %s %v %q", r.URL, h, b)
	return metadataWire{h, string(b), r.URL.RawQuery}
}

func checkUserAgent(t *testing.T, h http.Header, want string) {
	t.Helper()
	if got := h.Values("User-Agent"); !slices.Equal(got, []string{want}) {
		t.Errorf("upstream User-Agent = %q, want [%q]", got, want)
	}
}

func TestGeneralMetadata(t *testing.T) {
	t.Parallel()
	seen := make(chan metadataWire, 2)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- readMetadata(t, r)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, sessionSuccess)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,upstream_session_header='CommandCodeSessionId',updated_at=ag_now();
 UPDATE models SET advanced_billing='{"request_multipliers":[{"json_pointer":"/metadata/plan","value":"gold","multiplier":2}]}',updated_at=ag_now();
 UPDATE channel_capabilities SET override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"Traceparent":"X-Renamed"},"set":{"X-Static":"admin"}},"request_json":[{"op":"add","path":"/extension","value":123}]}',updated_at=ag_now() WHERE operation='responses'`)
	checkSessionReply(t, inputPost(h, metadataRequest()), 200, sessionSuccess)
	raw := <-seen
	session := receivedSession(t, raw.h, customSession)
	if raw.h.Get("Session-Id") != "cache-A" || len(raw.h.Values("Baggage")) != 2 || raw.h.Get("X-Renamed") != "private-trace" || !strings.Contains(raw.body, `"root-A"`) {
		t.Fatal(raw)
	}
	sessionReceipts(t, s, 1, .012)
	publishChange(t, s, enableFilter)
	checkSessionReply(t, inputPost(h, metadataRequest()), 200, sessionSuccess)
	clean := <-seen
	if receivedSession(t, clean.h, customSession) != session || clean.h.Get("X-Static") != "admin" || clean.h.Get("Idempotency-Key") != "keep" || clean.query != "trace_id=visible" {
		t.Fatal(clean)
	}
	for _, name := range []string{"Session-Id", "Thread_Id", "Baggage", "Traceparent", "X-Renamed", "X-Stainless-Os"} {
		if clean.h.Values(name) != nil {
			t.Fatal(name, clean.h)
		}
	}
	var body map[string]json.RawMessage
	check(t, json.Unmarshal([]byte(clean.body), &body))
	if clean.h.Get("User-Agent") == "codex_cli_rs/1.0" || len(body) != 5 || string(body["extension"]) != "123" || string(body["model"]) != `"upstream-alias"` || string(body["input"]) != `"hello"` || string(body["safety_identifier"]) != `"safety"` || !bytes.Contains(body["tools"], []byte(`"user":{"minimum":9007199254740993}`)) {
		t.Fatal(clean)
	}
	check(t, s.Drain(t.Context()))
	checkChannelRow(t, s, "parity", 2, true)
	var logs int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs l JOIN request_settlements r ON r.request_id=l.id WHERE l.client_kind='codex' AND l.session_id='root-A' AND l.session_source='client_metadata.session_id' AND CAST(r.cost_amount AS DOUBLE PRECISION)=0.006`).Scan(&logs))
	if logs != 1 {
		t.Fatal(logs)
	}
}

func TestGeneralMetadataRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		filteredChannel string
		rawIndex        int
	}{{"parity", 1}, {"1", 0}} {
		t.Run(tc.filteredChannel, func(t *testing.T) {
			seen := make(chan metadataWire, 2)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				msg := readMetadata(t, r)
				seen <- msg
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(msg.body, `"upstream-alias"`) {
					w.WriteHeader(503)
					io.WriteString(w, sessionRejection)
					return
				}
				io.WriteString(w, sessionSuccess)
			}))
			defer up.Close()
			s := publicationService(t, up.URL)
			defer s.Close()
			h := s.Handler()
			sessionPaths(t, s)
			publishChange(t, s, `UPDATE upstream_channels SET filter_client_metadata=TRUE,upstream_user_agent='filtered/1',updated_at=ag_now() WHERE name='`+tc.filteredChannel+`'`)
			checkSessionReply(t, inputPost(h, metadataRequest()), 200, sessionSuccess)
			if len(seen) != 2 {
				t.Fatal(len(seen))
			}
			attempts := []metadataWire{<-seen, <-seen}
			raw, clean := attempts[tc.rawIndex], attempts[1-tc.rawIndex]
			checkUserAgent(t, raw.h, "codex_cli_rs/1.0")
			checkUserAgent(t, clean.h, "filtered/1")
			if raw.h.Get("Session-Id") != "cache-A" || !strings.Contains(raw.body, "root-A") || clean.h.Get("Session-Id") != "" || strings.Contains(clean.body, "root-A") {
				t.Fatal(attempts)
			}
			sessionReceipts(t, s, 1, .006)
		})
	}
}

func TestGeneralMetadataStream(t *testing.T) {
	t.Parallel()
	seen := make(chan metadataWire, 2)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dec, err := zstd.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		defer dec.Close()
		r.Body = dec.IOReadCloser()
		seen <- readMetadata(t, r)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+retireDone+"\n\n")
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, enableFilter+`; UPDATE channel_capabilities SET request_compression='zstd',updated_at=ag_now() WHERE operation='responses';
 UPDATE models SET advanced_billing='{"service_tiers":[{"id":"priority","multiplier":2}]}',updated_at=ag_now()`)
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	check(t, err)
	defer enc.Close()
	post := func(bodyTier, headerTier string) *httptest.ResponseRecorder {
		body := []byte(`{"model":"client-model","stream":true,"metadata":{"plan":"private"},"service_tier":` + bodyTier + `}`)
		r := inputRequest(bytes.NewReader(enc.EncodeAll(body, nil)))
		r.Header.Set("Content-Encoding", "zstd")
		r.Header.Set("OpenAI-Service-Tier", headerTier)
		r.Header.Set("Accept", "private")
		return inputPost(h, r)
	}
	checkSessionReply(t, post("null", "unknown"), 400, "unsupported_service_tier")
	if len(seen) != 0 {
		t.Fatal("sent invalid tier")
	}
	checkSessionReply(t, post("null", "priority"), 200, "response.completed")
	first := <-seen
	if first.h.Get("OpenAI-Service-Tier") != "priority" || first.h.Get("Accept") != "text/event-stream" || first.h.Get("Content-Encoding") != "zstd" || strings.Contains(first.body, "metadata") {
		t.Fatal(first)
	}
	checkSessionReply(t, post(`"priority"`, "unknown"), 200, "response.completed")
	second := <-seen
	if second.h.Values("OpenAI-Service-Tier") != nil || !strings.Contains(second.body, `"service_tier":"priority"`) {
		t.Fatal(second)
	}
	sessionReceipts(t, s, 2, .024)
}

type failingMetadata struct{ general.Provider }

func (failingMetadata) FilterJSON(provider.Input) ([]byte, error) { return nil, provider.ErrInvalid }

func TestGeneralMetadataFailure(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("filter failure dispatched") }))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, enableFilter)
	registry, err := provider.NewRegistry(failingMetadata{})
	check(t, err)
	check(t, s.Reload(provider.WithRegistry(t.Context(), registry)))
	s.ReportFailure = func(_ *routing.DisableBinding, _ int, _ string) { t.Error("filter failure reported against upstream") }
	checkSessionReply(t, inputPost(h, metadataRequest()), 400, "invalid_request")
	sessionReceipts(t, s, 1, 0)
	var outcome string
	check(t, s.DB.QueryRow(`SELECT upstream_outcome FROM request_metering_facts`).Scan(&outcome))
	if outcome != "not_started" || s.Load().Routing.Cooling != 0 {
		t.Fatal(outcome, s.Load().Routing)
	}
}

func TestGeneralMetadataOperations(t *testing.T) {
	t.Parallel()
	const userPart = "--abc\r\nContent-Disposition: form-data; name=\"user\"\r\n\r\nprivate\r\n"
	const multipart = "multipart/form-data; boundary=abc"
	const jsonType = "application/json"
	const chatSuccess = `{"id":"ok","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`
	for _, tc := range []struct{ op, path, contentType, body, keep, reply string }{
		{"chat_completion", "/v1/chat/completions", jsonType, `{"model":"client-model","messages":[{"role":"user","content":"hello"}],"user":"private","metadata":{"id":"private"},"prompt_cache_key":"private"}`, `"role":"user"`, chatSuccess},
		{"web_search", "/v1/alpha/search", jsonType, `{"model":"client-model","id":"business","settings":{"user":"nested"}}`, `"id":"business"`, sessionSuccess},
		{"images_generation", "/v1/images/generations", jsonType, `{"model":"client-model","prompt":"draw","user":"private","frame_count":3}`, `"frame_count":3`, sessionSuccess},
		{"images_edit", "/v1/images/edits", multipart, userPart + editHeader + "\x00pixels\xff\r\n" + userPart + "--abc--\r\n", "\x00pixels\xff", sessionSuccess},
	} {
		t.Run(tc.op, func(t *testing.T) {
			seen := make(chan metadataWire, 1)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen <- readMetadata(t, r)
				w.Header().Set("Content-Type", jsonType)
				io.WriteString(w, tc.reply)
			}))
			defer up.Close()
			s := publicationOperation(t, up.URL, tc.op)
			defer s.Close()
			s.ImageDir, s.ImageSpool.MaxBytes = t.TempDir(), 1<<20
			h := s.Handler()
			publishChange(t, s, enableFilter)
			r := inputRequest(strings.NewReader(tc.body))
			r.URL.Path = tc.path
			r.Header.Set("Content-Type", tc.contentType)
			r.Header.Set("X-Codex-Image-Turn-Id", "private")
			checkSessionReply(t, inputPost(h, r), 200, "ok")
			sessionReceipts(t, s, 1, .006)
			got := <-seen
			if got.h.Get("Content-Type") != tc.contentType || got.h.Values("X-Codex-Image-Turn-Id") != nil || strings.Contains(got.body, "private") || !strings.Contains(got.body, "upstream-alias") || !strings.Contains(got.body, tc.keep) {
				t.Fatal(got)
			}
		})
	}
}

func TestGeneralMetadataWS(t *testing.T) {
	t.Parallel()
	const beta = "responses_websockets=2026-02-06"
	const create = `{"type":"response.create","model":"client-model","prompt_cache_key":"private","client_metadata":{"tag":"private","ws_request_header_x_openai_internal_codex_responses_lite":"true"}}`
	f := newRetirementWS(t, publicationService)
	client, _, err := websocket.Dial(f.ctx, f.url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}, "Openai-Beta": {beta + ", private"}, "Traceparent": {"private"}}})
	check(t, err)
	defer client.CloseNow()
	f.turn(t, client, 1, create, "", retireDone)
	f.stats(t, 1, 0, 0, 1, 1)
	publishChange(t, f.Service, enableFilter)
	f.event(t, 1, "closed", "")
	f.send(t, client, retireResume)
	f.expect(t, client, "previous_response_not_found")
	f.send(t, client, create)
	msg := f.message(t, 2, "response.create", "")
	t.Logf("WS beta=%s create=%s", msg.header.Get("OpenAI-Beta"), msg.body)
	if msg.header.Get("OpenAI-Beta") != beta || msg.header.Values("Traceparent") != nil || msg.header.Get("X-OpenAI-Internal-Codex-Responses-Lite") != "" || strings.Contains(msg.body, "private") || !strings.Contains(msg.body, `"ws_request_header_x_openai_internal_codex_responses_lite":"true"`) {
		t.Fatal(msg.body)
	}
	f.send(t, msg.conn, `{"type":"response.created","response":{"id":"first"}}`)
	f.expect(t, client, "response.created")
	publishChange(t, f.Service, `UPDATE upstream_channels SET filter_client_metadata=FALSE,updated_at=ag_now()`)
	f.send(t, client, `{"type":"response.interrupt","response_id":"first","mode":"discard_partial_items","tag":"private"}`)
	interrupt := f.message(t, 2, "response.interrupt", "")
	t.Logf("WS interrupt=%s", interrupt.body)
	if !strings.Contains(interrupt.body, `"mode":"discard_partial_items"`) || !strings.Contains(interrupt.body, `"response_id":"first"`) || strings.Contains(interrupt.body, "private") {
		t.Fatal(interrupt.body)
	}
	f.send(t, msg.conn, `{"type":"response.interrupt.failed","response_id":"first"}`)
	f.expect(t, client, "response.interrupt.failed")
	f.send(t, msg.conn, retireDone)
	f.expect(t, client, retireDone)
	f.event(t, 2, "closed", "")
	f.stats(t, 0, 0, 2, 2, 2)
	f.send(t, client, create)
	fresh := f.message(t, 3, "response.create", "")
	if fresh.header.Get("Traceparent") != "private" || !strings.Contains(fresh.body, "private") {
		t.Fatal(fresh.body)
	}
	f.send(t, fresh.conn, retireDone)
	f.expect(t, client, retireDone)
	f.stats(t, 1, 0, 2, 3, 3)
}
