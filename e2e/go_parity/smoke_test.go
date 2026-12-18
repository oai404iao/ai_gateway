package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/target"
)

const smokeModel = "gateway-real-upstream-smoke-model"

type smokeTarget struct{ base, key, model string }
type smokeCase struct {
	operation, protocol, path string
	upstream                  smokeTarget
	timeout                   time.Duration
	codex                     bool
}

func smokePlan(mode string, getenv func(string) string) ([]smokeCase, error) {
	get := func(s string) string { return getenv("REAL_UPSTREAM_" + s) }
	seconds := 60
	if raw := get("TIMEOUT_SECONDS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 3 || n > 3600 {
			return nil, errors.New("timeout must be 3..3600 seconds")
		}
		seconds = n
	}
	profile := get("RESPONSES_PROFILE")
	codex := profile == "codex_oauth"
	if profile != "" && profile != "openai_compatible" && !codex {
		return nil, errors.New("unsupported Responses profile")
	}
	if codex && get("CODEX_GATEWAY_CONFIRMED") != "1" {
		return nil, errors.New("codex_oauth requires an explicitly confirmed Codex-backed gateway, not direct provider credentials")
	}
	chat := smokeTarget{get("BASE_URL"), get("API_KEY"), get("CHAT_COMPLETIONS_MODEL")}
	responses := smokeTarget{chat.base, chat.key, get("RESPONSES_MODEL")}
	ws := smokeTarget{get("WEBSOCKET_BASE_URL"), get("WEBSOCKET_API_KEY"), responses.model}
	if ws.base == "" && ws.key == "" {
		ws = responses
	}
	images := smokeTarget{get("IMAGES_BASE_URL"), get("IMAGES_API_KEY"), get("IMAGES_MODEL")}
	search := smokeTarget{get("SEARCH_BASE_URL"), get("SEARCH_API_KEY"), get("SEARCH_MODEL")}
	for _, group := range []struct {
		name     string
		upstream *smokeTarget
		optional bool
	}{{"Chat", &chat, false}, {"Responses", &responses, false}, {"WebSocket", &ws, false}, {"Images", &images, true}, {"Search", &search, true}} {
		up := group.upstream
		if group.optional && *up == (smokeTarget{}) {
			continue
		}
		base, err := target.NormalizeBase(up.base)
		if err != nil || !strings.HasPrefix(base, "https://") {
			return nil, fmt.Errorf("%s requires a valid HTTPS base URL", group.name)
		}
		if up.key == "" || strings.IndexFunc(up.key, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return nil, fmt.Errorf("%s requires a complete bearer credential", group.name)
		}
		if strings.TrimSpace(up.model) == "" || !utf8.ValidString(up.model) || utf8.RuneCountInString(up.model) > 300 || strings.IndexFunc(up.model, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("%s requires a valid model", group.name)
		}
		up.base = base
	}
	var cases []smokeCase
	add := func(op, protocol, path string, up smokeTarget) {
		cases = append(cases, smokeCase{op, protocol, "/v1/" + path, up, time.Duration(seconds) * time.Second, codex})
	}
	switch mode {
	case "all":
		add("chat_completion", "non_stream", "chat/completions", chat)
		add("chat_completion", "sse", "chat/completions", chat)
		if !codex {
			add("responses", "non_stream", "responses", responses)
		}
		add("responses", "sse", "responses", responses)
		add("responses-ws", "websocket", "responses", ws)
		if images.base != "" {
			add("images_generation", "non_stream", "images/generations", images)
		}
	case "search-only", "images-edit-only":
	default:
		return nil, errors.New("invalid smoke mode")
	}
	if images.base != "" && mode != "search-only" {
		add("images_edit", "non_stream", "images/edits", images)
	}
	if search.base != "" && mode != "images-edit-only" {
		add("web_search", "non_stream", "alpha/search", search)
	}
	if len(cases) == 0 {
		return nil, errors.New("selected mode needs its dedicated settings")
	}
	return cases, nil
}

func smokeGateway(t *testing.T, c smokeCase) (*relay.Service, string, string) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, "sqlite://"+filepath.Join(dir, "smoke.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	clientKey := rand.Text()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`CREATE TEMP TABLE smoke AS SELECT
 ag_md5_uuid('user') uid,ag_md5_uuid('group') grp,ag_md5_uuid('channel') ch,ag_md5_uuid('model') mid,
 ag_md5_uuid('profile') profile,ag_md5_uuid('rule') rule,ag_md5_uuid('tier') tier,ag_md5_uuid('capability') cap,
 ? op,? base,? secret,? model,? alias,? client_key,? timeout`, c.operation, c.upstream.base, c.upstream.key, c.upstream.model, smokeModel, clientKey, c.timeout.Milliseconds())
	if err != nil {
		t.Fatal("failed to bind smoke settings")
	}
	for i, stmt := range strings.Split(`
 INSERT INTO users(id,email,display_name,role,status,balance_amount) SELECT uid,'smoke@example.test','smoke','user','active','10' FROM smoke;
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) SELECT mid,alias,'smoke',1000000,'1','0.5','0.25','2',ag_now() FROM smoke;
 INSERT INTO routing_groups(id,name,enabled) SELECT grp,'smoke',1 FROM smoke;
 INSERT INTO group_identity_registry(id,label,canonical_group_id) SELECT grp,'smoke',grp FROM smoke;
 INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) SELECT ch,'smoke','bearer',secret,json_array(base) FROM smoke;
 INSERT INTO upstream_accesses(id,name,connector_kind,base_url,enabled,response_header_timeout_ms,stream_idle_timeout_ms) SELECT ch,'smoke','general',base,1,timeout,timeout FROM smoke;
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT ch,grp,ch,ch,'smoke',1 FROM smoke;
 INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions,allowed_group_ids) SELECT ag_md5_uuid('key'),uid,'smoke',client_key,'active',json_array('proxy'),json_array(grp) FROM smoke;
 INSERT INTO model_routing_profiles(id,model_id) SELECT profile,mid FROM smoke;
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models) SELECT cap,ch,op,1,json_array(model) FROM smoke;
 INSERT INTO channel_identity_registry(id,label,canonical_channel_id,capability_id) SELECT cap,op,ch,cap FROM smoke;
 INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) SELECT rule,profile,op,1 FROM smoke;
 INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) SELECT rule,op,ag_now(),rule FROM smoke;
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT tier,rule,op,0,'weighted_random' FROM smoke;
 INSERT INTO model_capability_candidates(tier_id,operation,capability_id,upstream_model,weight) SELECT tier,op,cap,model,1 FROM smoke;
 DROP TABLE smoke`, ";") {
		if _, err = tx.Exec(stmt); err != nil {
			t.Fatalf("smoke fixture statement %d failed", i+1)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal("smoke setup failed")
	}
	j, err := journal.Open(filepath.Join(dir, "journal"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	var identity string
	if db.QueryRow("SELECT database_id FROM _gateway_sqlite_identity").Scan(&identity) != nil || j.BindDatabase(identity) != nil {
		t.Fatal("cannot bind smoke journal")
	}
	s := &relay.Service{Runtime: &routing.Runtime{}, DB: db, SQLite: true, Journal: j, ImageDir: filepath.Join(dir, "images"), ImageMemory: 1 << 20}
	if s.Runtime.Reload(ctx, db, true) != nil {
		t.Fatal("smoke routing configuration rejected")
	}
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	return s, server.URL + c.path, clientKey
}

func smokeRequest(t *testing.T, c smokeCase, h http.Header) []byte {
	h.Set("Content-Type", "application/json")
	msg := map[string]any{"model": smokeModel}
	switch c.operation {
	case "chat_completion":
		msg["messages"] = []map[string]string{{"role": "user", "content": "Reply with OK."}}
		msg["max_tokens"] = 1
		msg["stream"] = c.protocol == "sse"
		if c.protocol == "sse" {
			msg["stream_options"] = map[string]bool{"include_usage": true}
		}
	case "responses", "responses-ws":
		msg["input"] = json.RawMessage(`[{"type":"message","role":"user","content":[{"type":"input_text","text":"Reply exactly OK."}]}]`)
		msg["stream"] = c.protocol != "non_stream"
		if c.operation == "responses" || c.codex {
			msg["max_output_tokens"] = 1
		}
		if c.operation == "responses-ws" {
			session, thread := uuid.NewString(), uuid.NewString()
			h.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
			h.Set("Session-Id", session)
			h.Set("Thread-Id", thread)
			h.Set("X-Client-Request-Id", thread)
			h.Set("Originator", "ai-gateway-real-upstream-smoke")
			msg["type"] = "response.create"
			msg["instructions"] = "Reply exactly OK."
			msg["store"] = false
			msg["tools"] = []string{}
			msg["tool_choice"] = "auto"
			msg["parallel_tool_calls"] = false
			msg["include"] = []string{}
			msg["reasoning"] = nil
			msg["client_metadata"] = map[string]string{"session_id": session, "thread_id": thread}
			h.Del("Content-Type")
		}
	case "web_search":
		h.Set("Originator", "codex_cli_rs")
		h.Set("X-Codex-Turn-Metadata", `{"search_context_size":"low","model_id":"`+smokeModel+`"}`)
		msg["id"] = "gateway-real-upstream-search-session"
		msg["commands"] = json.RawMessage(`{"search_query":[{"q":"official Rust programming language","domains":["rust-lang.org"]}]}`)
		msg["settings"] = map[string]bool{"external_web_access": true}
		msg["max_output_tokens"] = 300
	case "images_generation":
		msg["prompt"] = "Create a solid red square."
		msg["n"] = 1
		msg["quality"] = "low"
		msg["size"] = "1024x1024"
	case "images_edit":
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		for name, value := range map[string]string{"model": smokeModel, "prompt": "Keep this image visually unchanged.", "size": "1024x1024", "n": "1", "quality": "low"} {
			if err := w.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
		part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="image"; filename="input.png"`}, "Content-Type": {"image/png"}})
		if err != nil || png.Encode(part, image.NewGray(image.Rect(0, 0, 1024, 1024))) != nil || w.Close() != nil {
			t.Fatal("cannot build image edit fixture")
		}
		h.Set("Content-Type", w.FormDataContentType())
		return b.Bytes()
	}
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if c.codex && c.operation == "responses" {
		z, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		h.Set("Content-Encoding", "zstd")
		return z.EncodeAll(b, nil)
	}
	return b
}

type smokeEvent struct {
	Type    string          `json:"type"`
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		Finish *string `json:"finish_reason"`
	} `json:"choices"`
	Response struct {
		Usage json.RawMessage `json:"usage"`
	} `json:"response"`
}

func smokeSummary(raw []byte, chat bool) json.RawMessage {
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(raw))
	var summary json.RawMessage
	for block := range strings.SplitSeq(text, "\n\n") {
		var data []string
		var event smokeEvent
		for line := range strings.SplitSeq(block, "\n") {
			if x, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(x, " "))
			}
			if x, ok := strings.CutPrefix(line, "event:"); ok {
				event.Type = strings.TrimSpace(x)
			}
		}
		value := strings.Join(data, "\n")
		if value == "" {
			continue
		}
		if value == "[DONE]" {
			break
		}
		if json.Unmarshal([]byte(value), &event) != nil {
			return nil
		}
		if !chat {
			switch event.Type {
			case "response.completed":
				return event.Response.Usage
			case "response.failed", "response.incomplete", "response.cancelled", "error":
				return nil
			}
			continue
		}
		if event.Choices != nil && len(event.Choices) == 0 {
			summary = event.Usage
		}
		for _, choice := range event.Choices {
			if choice.Finish != nil {
				summary = event.Usage
			}
		}
	}
	return summary
}

func smokeWire(t *testing.T, ctx context.Context, c smokeCase, endpoint, key string) json.RawMessage {
	t.Helper()
	h := make(http.Header)
	h.Set("Authorization", "Bearer "+key)
	body := smokeRequest(t, c, h)
	client := &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	if c.protocol == "websocket" {
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), &websocket.DialOptions{HTTPHeader: h, HTTPClient: client})
		if err != nil {
			t.Fatal("local WebSocket upgrade failed")
		}
		defer conn.CloseNow()
		conn.SetReadLimit(16 << 20)
		if conn.Write(ctx, websocket.MessageText, body) != nil {
			t.Fatal("WebSocket write failed")
		}
		for {
			kind, data, err := conn.Read(ctx)
			var e smokeEvent
			if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &e) != nil {
				t.Fatal("expected WebSocket response.completed")
			}
			switch e.Type {
			case "response.completed":
				return e.Response.Usage
			case "response.failed", "response.incomplete", "response.cancelled", "error":
				t.Fatal("unsuccessful WebSocket response")
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal("local smoke request invalid")
	}
	req.Header = h
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("local smoke transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("unexpected gateway status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20+1))
	if err != nil || len(raw) > 64<<20 {
		t.Fatal("invalid or oversized response")
	}
	if c.protocol == "sse" {
		kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if kind != "text/event-stream" {
			t.Fatal("expected event stream")
		}
		return smokeSummary(raw, c.operation == "chat_completion")
	}
	var result struct {
		Usage  json.RawMessage `json:"usage"`
		Output json.RawMessage `json:"output"`
		Data   []struct {
			Image string `json:"b64_json"`
			URL   string `json:"url"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil {
		t.Fatal("expected JSON response")
	}
	if c.operation == "web_search" {
		var output string
		if json.Unmarshal(result.Output, &output) != nil || strings.TrimSpace(output) == "" {
			t.Fatal("missing search output")
		}
	}
	if strings.HasPrefix(c.operation, "images_") {
		if len(result.Data) == 0 {
			t.Fatal("missing image output")
		}
		for _, item := range result.Data {
			image, err := base64.StdEncoding.DecodeString(item.Image)
			if err == nil && len(image) > 0 {
				continue
			}
			u, err := url.Parse(item.URL)
			if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
				t.Fatal("invalid image output")
			}
		}
	}
	return result.Usage
}

type smokeDetails struct {
	Cached    int64  `json:"cached_tokens"`
	Write     *int64 `json:"cache_write_tokens"`
	Creation  int64  `json:"cache_creation_tokens"`
	Reasoning int64  `json:"reasoning_tokens"`
}

func smokeUsage(t *testing.T, raw []byte, chat bool) billing.Usage {
	t.Helper()
	var u struct {
		In                *int64       `json:"input_tokens"`
		Out               *int64       `json:"output_tokens"`
		Input             smokeDetails `json:"input_tokens_details"`
		Output            smokeDetails `json:"output_tokens_details"`
		Prompt            *int64       `json:"prompt_tokens"`
		Completion        *int64       `json:"completion_tokens"`
		Hit               *int64       `json:"prompt_cache_hit_tokens"`
		PromptDetails     smokeDetails `json:"prompt_tokens_details"`
		CompletionDetails smokeDetails `json:"completion_tokens_details"`
	}
	if json.Unmarshal(raw, &u) != nil {
		t.Fatal("missing terminal usage")
	}
	if chat {
		u.In, u.Out, u.Input, u.Output = u.Prompt, u.Completion, u.PromptDetails, u.CompletionDetails
		if u.Hit != nil {
			u.Input.Cached = *u.Hit
		}
	}
	if u.Input.Write != nil {
		u.Input.Creation = *u.Input.Write
	}
	if u.In == nil || u.Out == nil || *u.Out <= 0 {
		t.Fatal("incomplete terminal usage")
	}
	return billing.Usage{Input: *u.In, Output: *u.Out, Cached: u.Input.Cached, CacheWrite: u.Input.Creation, Reasoning: u.Output.Reasoning}
}

func runSmoke(t *testing.T, c smokeCase) {
	s, endpoint, key := smokeGateway(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), c.timeout)
	defer cancel()
	started := time.Now()
	raw := smokeWire(t, ctx, c, endpoint, key)
	var n int
	for n == 0 {
		if s.Drain(ctx) != nil || s.DB.QueryRowContext(ctx, "SELECT count(*) FROM request_logs").Scan(&n) != nil {
			t.Fatal("terminal log unavailable")
		}
		if n == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("terminal log timed out")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	var cost sql.NullString
	var got billing.Usage
	err := s.DB.QueryRow(`SELECT coalesce(l.input_tokens,0),coalesce(l.cached_input_tokens,0),coalesce(l.cache_write_tokens,0),coalesce(l.output_tokens,0),coalesce(l.reasoning_tokens,0),f.cost_amount
 FROM request_logs l JOIN request_metering_facts f ON l.id=f.id LEFT JOIN request_settlements s ON s.request_id=f.id
 WHERE l.api_operation=? AND l.request_protocol=? AND l.outcome='succeeded' AND l.error_code IS NULL AND l.client_model=? AND l.upstream_model=?
 AND f.currency='USD' AND f.price_unit_tokens=1000000 AND f.input_unit_price='1' AND f.cached_input_unit_price='0.5' AND f.cache_write_unit_price='0.25' AND f.output_unit_price='2'
 AND l.cost_amount IS f.cost_amount AND s.cost_amount IS f.cost_amount
 AND f.input_tokens IS l.input_tokens AND f.output_tokens IS l.output_tokens AND f.cached_input_tokens IS l.cached_input_tokens
 AND f.cache_write_tokens IS l.cache_write_tokens AND f.reasoning_tokens IS l.reasoning_tokens`, c.operation, c.protocol, smokeModel, c.upstream.model).Scan(&got.Input, &got.Cached, &got.CacheWrite, &got.Output, &got.Reasoning, &cost)
	if n != 1 || err != nil {
		t.Fatal("expected one successful log with matching model, price and settlement")
	}
	if c.operation != "web_search" || (len(raw) > 0 && string(raw) != "null") {
		want := smokeUsage(t, raw, c.operation == "chat_completion")
		amount, err := billing.Calculate(billing.Price{Unit: 1000000, Input: "1", Cached: "0.5", CacheWrite: "0.25", Output: "2"}, want)
		if err != nil || got != want || !cost.Valid || strings.TrimRight(strings.TrimRight(amount, "0"), ".") != cost.String {
			t.Fatal("terminal usage or settlement differs from wire")
		}
	}
	t.Logf("%s %s elapsed_ms=%d input_tokens=%d output_tokens=%d", c.operation, c.protocol, time.Since(started).Milliseconds(), got.Input, got.Output)
}
