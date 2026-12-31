package relay_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

const (
	toolDefinition = `"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	firstQuestion  = `{"role":"user","content":"Use lookup to remember Acorn"}`
	functionCall   = `{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}","status":"completed"}`
	toolOutput     = `{"type":"function_call_output","call_id":"call_1","output":"oak"}`
	lastQuestion   = `{"role":"user","content":"Which seed?"}`
)

func nativeTurn(items ...string) string {
	return `{"model":"client-model","stream":true,` + toolDefinition + `,"input":[` + strings.Join(items, ",") + `]}`
}
func messageItem(id, text string) string {
	return fmt.Sprintf(`{"id":"msg_%s","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":%q,"annotations":[]}]}`, id, text)
}
func turnEvents(id, parent, output string, parts ...string) []string {
	prefix := fmt.Sprintf(`"id":%q,"model":"wire-model","previous_response_id":%s`, id, parent)
	events := []string{`{"type":"codex.response.metadata","headers":{"x-codex-turn-state":"state-` + id + `"}}`,
		`{"type":"response.created","response":{` + prefix + `,"status":"in_progress","output":[]}}`}
	events = append(events, parts...)
	return append(events, `{"type":"response.output_item.done","output_index":0,"item":`+output+`}`,
		`{"type":"response.completed","response":{`+prefix+`,"status":"completed","output":[`+output+`],"usage":{"input_tokens":4,"output_tokens":1,"attribution":"internal"}}}`)
}
func textEvents(id, parent, text string) []string {
	return turnEvents(id, parent, messageItem(id, text),
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_`+id+`","role":"assistant","content":[],"status":"in_progress"}}`,
		`{"type":"response.output_text.delta","item_id":"msg_`+id+`","output_index":0,"content_index":0,"delta":"`+text+`"}`)
}
func toolEvents() []string {
	return turnEvents("R1", `null`, functionCall,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{}"}`)
}

type continuationPeer struct {
	upgrades, creates, posts atomic.Int32
	handle                   func(int, []byte) []string
	httpReply                func(http.ResponseWriter, *http.Request)
	reject                   int
	beforeUpgrade            func()
	beforeTerminal           func()
}

func (p *continuationPeer) serve(t *testing.T, mode string) (*relay.Service, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			p.posts.Add(1)
			if p.httpReply == nil {
				http.Error(w, "unexpected full HTTP", 500)
				return
			}
			p.httpReply(w, r)
			return
		}
		p.upgrades.Add(1)
		if p.beforeUpgrade != nil {
			p.beforeUpgrade()
		}
		if p.reject != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(p.reject)
			io.WriteString(w, `{"error":{"code":"refused"}}`)
			return
		}
		if r.URL.Path != "/api/responses" || r.Header.Get("OpenAI-Beta") != "responses_websockets=2026-02-06" {
			t.Errorf("invalid upgrade %s beta=%q", r.URL, r.Header.Get("OpenAI-Beta"))
		}
		if r.Header.Get("Thread_Id") != "" || r.Header.Get("X-Codex-Parent-Thread-Id") != "" {
			t.Error("forwarded a filtered branch header")
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				return
			}
			turn := int(p.creates.Add(1))
			if p.handle == nil {
				t.Errorf("unexpected create: %s", b)
				return
			}
			events := p.handle(turn, b)
			if events == nil {
				return
			}
			for _, event := range events {
				if p.beforeTerminal != nil && strings.Contains(event, "response.completed") {
					p.beforeTerminal()
				}
				if conn.Write(ctx, websocket.MessageText, []byte(event)) != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(up.Close)
	s, url := oauthRelayFixture(t, ctx, up.URL+"/api", "codex", `{"account_id":"mock-account"}`, false, nil)
	s.TransportSocket = os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
	if s.TransportSocket != "" {
		publishChange(t, s, `UPDATE upstream_credentials SET transport_kind='rust',updated_at=ag_now()`)
	}
	publishChange(t, s, `UPDATE channel_capabilities SET responses_continuation='`+mode+`',updated_at=ag_now()`)
	transport := s.Runtime.Current().Routes[[2]string{"responses", "client-model"}].Candidates[0].Transport
	if (transport == "rust") != (s.TransportSocket != "") {
		t.Fatalf("unexpected transport %s", transport)
	}
	t.Log("transport", transport)
	return s, url
}
func continuationPOST(t *testing.T, url, body string, status int) (string, http.Header) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := http.DefaultClient.Do(continuationRequest(t, ctx, url, body))
	check(t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	check(t, err)
	if res.StatusCode != status {
		t.Fatalf("HTTP %d, expected %d: %s", res.StatusCode, status, b)
	}
	return string(b), res.Header
}
func continuationRequest(t *testing.T, ctx context.Context, url, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(body))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "acorn-session")
	return req
}
func (p *continuationPeer) counts(t *testing.T, upgrades, creates, posts int32) {
	t.Helper()
	if p.upgrades.Load() != upgrades || p.creates.Load() != creates || p.posts.Load() != posts {
		t.Fatalf("upgrades=%d creates=%d posts=%d", p.upgrades.Load(), p.creates.Load(), p.posts.Load())
	}
}
func threeTurnPeer(t *testing.T) *continuationPeer {
	var seed, result string
	return &continuationPeer{handle: func(turn int, b []byte) []string {
		var msg struct {
			Type, Model string
			Parent      string `json:"previous_response_id"`
			Input       []json.RawMessage
		}
		if json.Unmarshal(b, &msg) != nil || msg.Type != "response.create" || msg.Model != "wire-model" || len(msg.Input) != 1 {
			t.Errorf("unexpected turn %d: %s", turn, b)
			return nil
		}
		switch turn {
		case 1:
			if msg.Parent != "" || !strings.Contains(string(msg.Input[0]), "Acorn") {
				t.Errorf("first create: %s", b)
			}
			seed = "Acorn"
			return toolEvents()
		case 2:
			if msg.Parent != "R1" || !strings.Contains(string(msg.Input[0]), "call_1") || !strings.Contains(string(msg.Input[0]), "oak") {
				t.Errorf("tool result: %s", b)
			}
			result = "oak"
			return textEvents("R2", `"R1"`, result)
		case 3:
			if msg.Parent != "R2" || !strings.Contains(string(msg.Input[0]), "Which seed?") {
				t.Errorf("last create: %s", b)
			}
			return textEvents("R3", `"R2"`, seed+" grows into "+result)
		}
		return nil
	}}
}

func TestContinuationThreeTurns(t *testing.T) {
	p := threeTurnPeer(t)
	s, url := p.serve(t, "auto")
	checkTurns(t, s, url, p, []string{nativeTurn(firstQuestion), nativeTurn(firstQuestion, functionCall, toolOutput), nativeTurn(firstQuestion, functionCall, toolOutput, messageItem("R2", "oak"), lastQuestion)}, "response.completed")
}

func TestContinuationBranchIsolation(t *testing.T) {
	for _, name := range []string{"Thread_Id", "X-Codex-Parent-Thread-Id"} {
		t.Run(name, func(t *testing.T) {
			p := &continuationPeer{handle: func(_ int, b []byte) []string {
				if strings.Contains(string(b), "previous_response_id") || strings.Contains(string(b), "private-branch-") {
					t.Errorf("unexpected branch or parent in create: %s", b)
				}
				return toolEvents()
			}}
			_, url := p.serve(t, "auto")
			for i, body := range []string{nativeTurn(firstQuestion), nativeTurn(firstQuestion, functionCall, toolOutput)} {
				req := continuationRequest(t, t.Context(), url, body)
				req.Header.Set("User-Agent", "codex_cli_rs/1.0")
				req.Header.Set(name, fmt.Sprintf("private-branch-%d", i))
				res, err := http.DefaultClient.Do(req)
				check(t, err)
				_, err = io.Copy(io.Discard, res.Body)
				res.Body.Close()
				check(t, err)
				if res.StatusCode != 200 {
					t.Fatal(res.Status)
				}
			}
			p.counts(t, 2, 2, 0)
		})
	}
}

func TestContinuationChatThreeTurns(t *testing.T) {
	p := threeTurnPeer(t)
	s, url := p.serve(t, "auto")
	publishChange(t, s, chatToResponses)
	chat := func(messages ...string) string {
		return `{"model":"client-model","stream":true,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{}}}}],"messages":[` + strings.Join(messages, ",") + `]}`
	}
	const call = `{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"call_1","function":{"name":"lookup","arguments":"{}"}}]}`
	const result = `{"role":"tool","tool_call_id":"call_1","content":"oak"}`
	url = strings.TrimSuffix(url, "/responses") + "/chat/completions"
	checkTurns(t, s, url, p, []string{chat(firstQuestion), chat(firstQuestion, call, result), chat(firstQuestion, call, result, `{"role":"assistant","content":"oak"}`, lastQuestion)}, "[DONE]")
}

func checkTurns(t *testing.T, s *relay.Service, url string, p *continuationPeer, requests []string, terminal string) {
	t.Helper()
	for i, req := range requests {
		body, h := continuationPOST(t, url, req, 200)
		if !strings.Contains(h.Get("Content-Type"), "text/event-stream") || h.Get("X-Codex-Turn-State") != fmt.Sprintf("state-R%d", i+1) || !strings.Contains(body, []string{"call_1", "oak", "Acorn grows into oak"}[i]) || !strings.Contains(body, terminal) || strings.Contains(body, `"previous_response_id":"R`) || strings.Contains(body, "codex.response.metadata") || strings.Contains(body, "attribution") {
			t.Fatalf("turn %d: headers=%v body=%s", i+1, h, body)
		}
	}
	checkTurnSettlements(t, s, p)
}

func checkTurnSettlements(t *testing.T, s *relay.Service, p *continuationPeer) {
	t.Helper()
	p.counts(t, 1, 3, 0)
	s.Wait()
	check(t, s.Drain(t.Context()))
	var count, full, delta int
	check(t, s.DB.QueryRow(`SELECT count(*),count(*) FILTER (WHERE l.dispatch='ws_full'),count(*) FILTER (WHERE l.dispatch='ws_delta')
 FROM request_metering_facts f JOIN request_settlements s ON f.id=s.request_id JOIN request_logs l ON l.id=f.id
 WHERE l.request_protocol='sse' AND l.target_operation='responses' AND f.input_tokens=4 AND f.output_tokens=1 AND s.cost_amount='0.006' AND l.outcome='succeeded'`).Scan(&count, &full, &delta))
	if count != 3 || full != 1 || delta != 2 || s.Load().Ledger.Committed != 3 {
		t.Fatalf("settled %d/3, full=%d delta=%d, load=%+v", count, full, delta, s.Load())
	}
}

func replyHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct{ Input []json.RawMessage }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Input) == 0 {
		http.Error(w, "expected full input", 400)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range toolEvents() {
		fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func TestContinuationObserveAndOff(t *testing.T) {
	p := &continuationPeer{httpReply: replyHTTP}
	s, url := p.serve(t, "observe")
	continuationPOST(t, url, nativeTurn(firstQuestion), 200)
	continuationPOST(t, url, nativeTurn(firstQuestion, functionCall, toolOutput), 200)
	stats := s.Load().Continuation
	if stats.WouldDeltaTotal != 1 || stats.ObserveTotal != 2 || stats.HTTPFullTotal != 2 || stats.ShadowEntries != 1 {
		t.Fatalf("observe: %+v", stats)
	}
	load := diagnosticAdmin(t, s)("GET", "system/load", "", "")
	var snapshot struct {
		Continuation map[string]any `json:"responses_continuation"`
	}
	check(t, json.Unmarshal(load.Body.Bytes(), &snapshot))
	if snapshot.Continuation["would_delta_total"] != float64(1) || snapshot.Continuation["ws_upgrade_total"] != float64(0) {
		t.Fatalf("unexpected admin load: %s", load.Body)
	}
	publishChange(t, s, `UPDATE channel_capabilities SET responses_continuation='off',updated_at=ag_now()`)
	continuationPOST(t, url, nativeTurn(firstQuestion), 200)
	stats = s.Load().Continuation
	if stats.EligibleTotal != 2 || stats.ShadowEntries != 0 {
		t.Fatalf("off: %+v", stats)
	}
	p.counts(t, 0, 0, 3)
}

func TestContinuationUpgradeFailure(t *testing.T) {
	p := &continuationPeer{httpReply: replyHTTP, reject: 426}
	_, url := p.serve(t, "auto")
	continuationPOST(t, url, nativeTurn(firstQuestion), 200)
	p.counts(t, 1, 0, 1)
}

func TestContinuationHandshakeDenied(t *testing.T) {
	p := &continuationPeer{reject: 403}
	_, url := p.serve(t, "auto")
	body, _ := continuationPOST(t, url, nativeTurn(firstQuestion), 403)
	if !strings.Contains(body, `"refused"`) {
		t.Fatalf("missing denial: %s", body)
	}
	p.counts(t, 1, 0, 0)
}

func TestContinuationRejectionBeforeFirstEvent(t *testing.T) {
	p := &continuationPeer{handle: func(int, []byte) []string {
		time.Sleep(150 * time.Millisecond)
		return []string{`{"type":"codex.rate_limits"}`, `{"type":"error","status":429,"headers":{"retry-after":4},"error":{"code":"rate_limit_exceeded","message":"slow down"}}`}
	}}
	_, url := p.serve(t, "auto")
	body, h := continuationPOST(t, url, nativeTurn(firstQuestion), 429)
	if h.Get("Retry-After") != "4" || !strings.Contains(body, `"slow down"`) {
		t.Fatalf("lost rejection: %v %s", h, body)
	}
	p.counts(t, 1, 1, 0)
}

func TestContinuationDropAfterCreate(t *testing.T) {
	p := &continuationPeer{handle: func(int, []byte) []string { return nil }}
	_, url := p.serve(t, "auto")
	continuationPOST(t, url, nativeTurn(firstQuestion), 502)
	p.counts(t, 1, 1, 0)
}

func TestContinuationLostParent(t *testing.T) {
	p := &continuationPeer{handle: func(turn int, b []byte) []string {
		if turn == 1 {
			return toolEvents()
		}
		if !strings.Contains(string(b), `"previous_response_id":"R1"`) {
			t.Errorf("no delta: %s", b)
		}
		return []string{`{"type":"error","status":400,"error":{"code":"previous_response_not_found"}}`}
	}}
	s, url := p.serve(t, "auto")
	continuationPOST(t, url, nativeTurn(firstQuestion), 200)
	body, _ := continuationPOST(t, url, nativeTurn(firstQuestion, functionCall, toolOutput), 502)
	if !strings.Contains(body, "upstream_continuation_lost") || s.Load().Continuation.WSLostTotal != 1 {
		t.Fatalf("missing parent failure: %s", body)
	}
	p.counts(t, 1, 2, 0)
}

func TestContinuationFirstEventDeadline(t *testing.T) {
	p := &continuationPeer{handle: func(int, []byte) []string { return []string{`{"type":"codex.response.metadata"}`} }}
	s, url := p.serve(t, "auto")
	publishChange(t, s, `UPDATE upstream_accesses SET connect_timeout_ms=800,response_header_timeout_ms=1000,updated_at=ag_now()`)
	body, _ := continuationPOST(t, url, nativeTurn(firstQuestion), 504)
	if !strings.Contains(body, "response_header_timeout") {
		t.Fatalf("wrong timeout: %s", body)
	}
	p.counts(t, 1, 1, 0)
}

func TestContinuationConflictingParentIsNotDelivered(t *testing.T) {
	p := &continuationPeer{handle: func(int, []byte) []string {
		return textEvents("R1", `"other-session"`, "stale")
	}}
	s, url := p.serve(t, "auto")
	body, _ := continuationPOST(t, url, nativeTurn(firstQuestion), 502)
	if !strings.Contains(body, "invalid_upstream_websocket_message") || strings.Contains(body, "stale") || s.Load().Continuation.Idle != 0 {
		t.Fatalf("conflicting parent: %s", body)
	}
	p.counts(t, 1, 1, 0)
}

func TestContinuationCancellationDrainsUsage(t *testing.T) {
	release := make(chan struct{})
	p := &continuationPeer{handle: func(int, []byte) []string { return toolEvents() }, beforeTerminal: func() {
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}}
	s, url := p.serve(t, "auto")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := http.DefaultClient.Do(continuationRequest(t, ctx, url, nativeTurn(firstQuestion)))
	check(t, err)
	cancel()
	res.Body.Close()
	awaitBackground(t, func() bool { return s.Load().Draining == 1 })
	close(release)
	s.Wait()
	check(t, s.Drain(t.Context()))
	var settled int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_logs l JOIN request_settlements s ON l.id=s.request_id WHERE l.delivery_outcome='disconnected' AND l.usage_state='final' AND l.calculated_amount='0.006' AND s.cost_amount='0'`).Scan(&settled))
	if settled != 1 || s.Load().Continuation.Idle != 0 {
		t.Fatalf("settled %d, load=%+v", settled, s.Load())
	}
	p.counts(t, 1, 1, 0)
}

func TestContinuationDuplicateInputStaysHTTP(t *testing.T) {
	p := &continuationPeer{httpReply: replyHTTP}
	_, url := p.serve(t, "auto")
	continuationPOST(t, url, strings.Replace(nativeTurn(firstQuestion), `"stream":true`, `"ignored":0,"\u0069gnored":1,"stream":true`, 1), 200)
	p.counts(t, 0, 0, 1)
}

func TestContinuationRecheckDuringUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		status       int
		posts        int32
	}{
		{"off", `UPDATE channel_capabilities SET responses_continuation='off',updated_at=ag_now()`, 200, 1},
		{"revoke", `UPDATE api_keys SET status='disabled',updated_at=ag_now()`, 401, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			p := &continuationPeer{httpReply: replyHTTP, beforeUpgrade: func() {
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}}
			s, url := p.serve(t, "auto")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req := continuationRequest(t, ctx, url, nativeTurn(firstQuestion))
			done := make(chan error, 1)
			go func() {
				res, err := http.DefaultClient.Do(req)
				if err == nil {
					defer res.Body.Close()
					if res.StatusCode != tc.status {
						err = fmt.Errorf("status=%s, want %d", res.Status, tc.status)
					}
				}
				done <- err
			}()
			awaitBackground(t, func() bool { return p.upgrades.Load() == 1 })
			publishChange(t, s, tc.change)
			close(release)
			check(t, <-done)
			p.counts(t, 1, 0, tc.posts)
			var revision int32
			check(t, s.DB.QueryRow(`SELECT coalesce(sum(revision),0) FROM session_channel_bindings`).Scan(&revision))
			if revision != tc.posts {
				t.Fatalf("expected one binding revision per HTTP send, got %d", revision)
			}
		})
	}
}

const continuationReplaceScript = `
 INSERT INTO transform_scripts(id,name,sdk_version,source,updated_at) VALUES(ag_md5_uuid('js'),'mock',1,'draft',ag_now());
 INSERT INTO transform_script_versions(script_id,version,sdk_version,source,hooks,config_schema,digest,published_by,published_at)
 SELECT ag_md5_uuid('js'),1,1,'transform({replace:{"old.example":"new.site"}})','["replace"]','{}','sample',id,ag_now() FROM users WHERE email='relay@example.test';
 UPDATE transform_scripts SET active_version=1;
 INSERT INTO capability_scripts SELECT id,0,ag_md5_uuid('js'),1,'{}' FROM channel_capabilities;`

func TestContinuationChatScriptChangesHistory(t *testing.T) {
	p := &continuationPeer{handle: func(turn int, b []byte) []string {
		if strings.Contains(string(b), "previous_response_id") || !strings.Contains(string(b), `"effort":"high"`) {
			t.Errorf("turn %d: %s", turn, b)
		}
		if turn == 1 {
			return textEvents("R1", `null`, "old.example")
		}
		if !strings.Contains(string(b), "NEW.SITE") {
			t.Errorf("missing delivered history: %s", b)
		}
		return textEvents("R2", `null`, "answer")
	}}
	s, url := p.serve(t, "auto")
	publishChange(t, s, chatToResponses+strings.ReplaceAll(liveScript, "proto@example.test", "relay@example.test"))
	url = strings.TrimSuffix(url, "/responses") + "/chat/completions"
	const start = `{"model":"client-model","stream":true,"messages":[{"role":"user","content":"What site?"}`
	got, _ := continuationPOST(t, url, start+`]}`, 200)
	if !strings.Contains(got, "NEW.SITE") || strings.Contains(got, "old.example") || s.Load().Continuation.Idle != 0 {
		t.Fatalf("changed delivery: %s; load=%+v", got, s.Load().Continuation)
	}
	got, _ = continuationPOST(t, url, start+`,{"role":"assistant","content":"NEW.SITE"},{"role":"user","content":"Why?"}]}`, 200)
	if !strings.Contains(got, "ANSWER") {
		t.Fatalf("unexpected second reply: %s", got)
	}
	p.counts(t, 2, 2, 0)
}
