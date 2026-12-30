package relay_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

type wsCreate struct {
	Type, Model string
	CacheKey    string `json:"prompt_cache_key"`
	Metadata    struct {
		Session string `json:"session_id"`
		Turn    string `json:"turn_id"`
	} `json:"client_metadata"`
	Store      *bool
	Previous   string `json:"previous_response_id"`
	connection int32
	intent     string
	intentErr  error
	rotated    bool
	newAccount bool
	path       string
	header     http.Header
}

type wsReload struct {
	ctx                 context.Context
	s                   *relay.Service
	client              *websocket.Conn
	handshakes, creates atomic.Int32
	seen                chan wsCreate
	base, gateway       string
}

func newWSReload(t *testing.T, service func(*testing.T, string) *relay.Service) *wsReload {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	f := &wsReload{ctx: ctx, seen: make(chan wsCreate, 1)}
	up := httptest.NewUnstartedServer(http.HandlerFunc(f.upstream))
	f.base = "http://" + up.Listener.Addr().String()
	f.s = service(t, f.base)
	up.Start()
	t.Cleanup(up.Close)
	check(t, f.s.Runtime.Reload(ctx, f.s.DB, f.s.SQLite))
	server := httptest.NewServer(f.s.Handler())
	t.Cleanup(server.Close)
	t.Cleanup(f.s.Close)
	f.gateway = server.Listener.Addr().String()
	f.connect(t)
	return f
}

func (f *wsReload) connect(t *testing.T) {
	t.Helper()
	c, _, err := websocket.Dial(f.ctx, "ws://"+f.gateway+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	t.Cleanup(func() { c.CloseNow() })
	f.client = c
}

func (f *wsReload) upstream(w http.ResponseWriter, r *http.Request) {
	n := f.handshakes.Add(1)
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	for {
		msg := wsCreate{connection: n, path: r.URL.Path, rotated: r.Header.Get("Authorization") == "Bearer rotated", newAccount: r.Header.Get("ChatGPT-Account-Id") == "other"}
		if wsjson.Read(f.ctx, c, &msg) != nil {
			return
		}
		msg.header = r.Header.Clone()
		id := f.creates.Add(1)
		// The intent must already exist when the physical peer sees the create.
		msg.intentErr = f.s.DB.QueryRowContext(f.ctx, `SELECT id FROM request_intents i WHERE api_operation='responses-ws' AND client_model='client-model'
 AND (SELECT count(*) FROM request_intents)=1 AND NOT EXISTS (SELECT 1 FROM request_settlements WHERE request_id=i.id)`).Scan(&msg.intent)
		select {
		case f.seen <- msg:
		case <-f.ctx.Done():
			return
		}
		frame := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp%d","usage":{"input_tokens":4,"output_tokens":1}}}`, id)
		if c.Write(f.ctx, websocket.MessageText, []byte(frame)) != nil {
			return
		}
	}
}

type wsReply struct {
	Type     string
	Status   int
	Error    struct{ Code string }
	Response struct{ ID string }
}

func (f *wsReload) send(t *testing.T, previous string) wsReply {
	t.Helper()
	msg := map[string]string{"type": "response.create", "model": "client-model"}
	if previous != "" {
		msg["previous_response_id"] = previous
	}
	check(t, wsjson.Write(f.ctx, f.client, msg))
	var reply wsReply
	check(t, wsjson.Read(f.ctx, f.client, &reply))
	return reply
}

func (f *wsReload) turn(t *testing.T, previous string, conn, turn int32, cost float64) wsCreate {
	t.Helper()
	reply := f.send(t, previous)
	if reply.Type != "response.completed" || reply.Response.ID != fmt.Sprintf("resp%d", turn) || f.creates.Load() != turn || f.handshakes.Load() != conn {
		t.Fatalf("previous=%s reply=%+v creates=%d handshakes=%d", previous, reply, f.creates.Load(), f.handshakes.Load())
	}
	msg := <-f.seen
	check(t, msg.intentErr)
	if msg.Type != "response.create" || msg.Previous != previous || msg.connection != conn || msg.Model == "" {
		t.Fatalf("unexpected create: %+v", msg)
	}
	for f.s.Load().WebSocket.Leased != 0 && f.ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, f.ctx.Err())
	check(t, f.s.Drain(f.ctx))
	var amount float64
	var receipts, intents int32
	check(t, f.s.DB.QueryRowContext(f.ctx, `SELECT s.cost_amount,
 (SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS REAL)>0), (SELECT count(*) FROM request_intents)
 FROM request_settlements s JOIN request_metering_facts m ON m.id=s.request_id AND m.cost_amount=s.cost_amount
 WHERE m.id=$1 AND m.outcome='succeeded' AND m.input_tokens=4 AND m.output_tokens=1`, msg.intent).Scan(&amount, &receipts, &intents))
	t.Logf("conn=%d create=%d previous=%s response=%s intent=%s settled=%g receipts=%d pending=%d", conn, turn, previous, reply.Response.ID, msg.intent, amount, receipts, intents)
	if amount != cost || receipts != turn || intents != 0 {
		t.Fatalf("want cost=%g receipts=%d pending=0", cost, turn)
	}
	return msg
}

func (f *wsReload) missing(t *testing.T, previous string) {
	t.Helper()
	connections, creates := f.handshakes.Load(), f.creates.Load()
	reply := f.send(t, previous)
	if reply.Type != "error" || reply.Status != 404 || reply.Error.Code != "previous_response_not_found" || f.handshakes.Load() != connections || f.creates.Load() != creates {
		t.Fatalf("previous=%s reply=%+v creates=%d handshakes=%d", previous, reply, f.creates.Load(), f.handshakes.Load())
	}
	t.Logf("previous=%s status=404 creates=%d handshakes=%d", previous, creates, connections)
}

func (f *wsReload) holdUpload(t *testing.T) func() {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(f.ctx, "tcp", f.gateway)
	check(t, err)
	t.Cleanup(func() { c.Close() })
	deadline, _ := f.ctx.Deadline()
	check(t, c.SetDeadline(deadline))
	_, err = io.WriteString(c, "POST /v1/responses HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer local-parity-only\r\nContent-Type: application/json\r\nContent-Length: 2\r\nExpect: 100-continue\r\n\r\n")
	check(t, err)
	r := bufio.NewReader(c)
	expect := func(status int) {
		t.Helper()
		res, err := http.ReadResponse(r, nil)
		check(t, err)
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("upload: %s, want %d", res.Status, status)
		}
	}
	expect(http.StatusContinue)
	return func() {
		_, err := io.WriteString(c, "{}")
		check(t, err)
		expect(http.StatusBadRequest)
	}
}

func TestWSResumeAfterConcurrentLimit(t *testing.T) {
	t.Parallel()
	checkWSResumeAfterLimit(t, publicationService, 1, 429, "concurrent_limit_exceeded", 3)
}

func TestWSResumeAfterGatewayBusy(t *testing.T) {
	t.Parallel()
	checkWSResumeAfterLimit(t, singleSlotService, 2, 503, "gateway_busy", 2)
}

func singleSlotService(t *testing.T, base string) *relay.Service {
	s := publicationService(t, base)
	s.Runtime.State().SetAdmissionLimits(1, 1)
	return s
}

func checkWSResumeAfterLimit(t *testing.T, service func(*testing.T, string) *relay.Service, concurrency, status int, code string, attempts int) {
	f := newWSReload(t, service)
	publishChange(t, f.s, fmt.Sprintf(`UPDATE api_keys SET max_concurrent_requests=%d,requests_per_minute=%d,updated_at=ag_now()`, concurrency, attempts+1))
	f.turn(t, "", 1, 1, .006)
	finishUpload := f.holdUpload(t)
	reply := f.send(t, "resp1")
	l := f.s.Load()
	t.Logf("status=%d code=%s routing=%+v pool=%+v", reply.Status, reply.Error.Code, l.Routing, l.WebSocket)
	if reply.Status != status || reply.Error.Code != code || l.WebSocket.Idle != 1 || l.WebSocket.Hits != 0 || l.WebSocket.Discarded != 0 || l.Routing.InFlight != 1 || l.Routing.Requests != attempts || l.Routed != 0 || f.handshakes.Load() != 1 || f.creates.Load() != 1 {
		t.Fatalf("denial: %+v load=%+v handshakes=%d creates=%d", reply, l, f.handshakes.Load(), f.creates.Load())
	}
	finishUpload()
	f.connect(t)
	f.turn(t, "resp1", 1, 2, .006)
	if l := f.s.Load(); l.Routing.Requests != attempts+1 || l.Routing.InFlight != 0 || l.WebSocket.Hits != 1 || l.WebSocket.Discarded != 0 {
		t.Fatalf("after resume: %+v", l)
	}
}

func TestWSReloadBilling(t *testing.T) {
	t.Parallel()
	const revision = `revision='af34a370-632d-4485-a9da-9a99e354bec1',updated_at=ag_now() WHERE operation='responses-ws'`
	t.Run("save_multiplier_and_revision", func(t *testing.T) {
		f := newWSReload(t, publicationService)
		f.turn(t, "", 1, 1, .006)
		publishChange(t, f.s, `UPDATE channel_capabilities SET billing_multiplier='2',`+revision)
		f.turn(t, "resp1", 1, 2, .012)
	})
	t.Run("separate_changes", func(t *testing.T) {
		f := newWSReload(t, publicationService)
		f.turn(t, "", 1, 1, .006)
		check(t, f.s.Reload(f.ctx))
		f.turn(t, "resp1", 1, 2, .006)
		publishChange(t, f.s, `UPDATE channel_capabilities SET billing_multiplier='2',updated_at=ag_now() WHERE operation='responses-ws'`)
		f.turn(t, "resp2", 1, 3, .012)
		publishChange(t, f.s, `UPDATE channel_capabilities SET `+revision)
		f.turn(t, "resp3", 1, 4, .012)
		setPrice(t, f.s, "3")
		f.turn(t, "resp4", 1, 5, .028)
		publishChange(t, f.s, `UPDATE model_capability_candidates SET weight=2;
 UPDATE models SET display_name='New model',updated_at=ag_now();
 UPDATE upstream_credentials SET name='New label',updated_at=ag_now();
 UPDATE upstream_accesses SET name='New access',response_header_timeout_ms=11000,revision='b770fd79-354f-4780-a768-ddbf9f79a92e',updated_at=ag_now()`)
		f.turn(t, "resp5", 1, 6, .028)
	})
	t.Run("empty_transform", func(t *testing.T) {
		f := newWSReload(t, publicationService)
		f.turn(t, "", 1, 1, .006)
		publishChange(t, f.s, `UPDATE channel_capabilities SET override_document='{"version":2,"api_format":"open_ai_responses","request_json":[]}',billing_multiplier='2',`+revision)
		f.turn(t, "resp1", 1, 2, .012)
	})
}

func TestWSReloadChannelUserAgent(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	publishChange(t, f.s, `INSERT INTO config_templates(id,name,document) VALUES('06a05221-ae22-49e4-9555-445349ae73ed','ua',
 '{"version":2,"api_format":"open_ai_responses","request_headers":{"rename":{"User-Agent":"X-Original"}}}');
 UPDATE channel_capabilities SET config_template_id=(SELECT id FROM config_templates WHERE name='ua'),
 override_document='{"version":2,"api_format":"open_ai_responses","request_headers":{"set":{"user-agent":"override/1"}}}',updated_at=ag_now() WHERE operation='responses-ws';
 UPDATE upstream_channels SET upstream_user_agent='fixed/1',updated_at=ag_now() WHERE name='B'`)
	f.dial(t, http.Header{"User-Agent": {"client/1"}})
	first := f.completed(t, retireCreate, "B", "", 1)
	checkUserAgent(t, first.header, "fixed/1")
	if first.header.Get("X-Original") != "client/1" {
		t.Fatal("template did not see the client User-Agent")
	}
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_user_agent='',updated_at=ag_now() WHERE name='B'`)
	next := f.completed(t, retireCreate, "B", "", 2)
	checkUserAgent(t, next.header, "override/1")
}

func TestWSReloadTarget(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, publicationService)
	publishChange(t, f.s, fmt.Sprintf(`UPDATE upstream_credentials SET allowed_base_urls='["%s","%s/next"]',updated_at=ag_now()`, f.base, f.base))
	f.turn(t, "", 1, 1, .006)
	publishChange(t, f.s, `UPDATE upstream_credentials SET secret='rotated',revision='ea5c85dd-c7ba-4550-a0bb-3413ef5a2e79',updated_at=ag_now()`)
	f.missing(t, "resp1")
	if !f.turn(t, "", 2, 2, .006).rotated {
		t.Fatal("new handshake did not carry the rotated credential")
	}
	publishChange(t, f.s, `UPDATE upstream_accesses SET base_url=base_url||'/next',updated_at=ag_now()`)
	f.missing(t, "resp2")
	if !strings.HasPrefix(f.turn(t, "", 3, 3, .006).path, "/next/") {
		t.Fatal("new handshake missed the new base path")
	}
	publishChange(t, f.s, `UPDATE channel_capabilities SET override_document='{"version":2,"api_format":"open_ai_responses","request_json":[{"op":"add","path":"/store","value":false}]}',updated_at=ag_now() WHERE operation='responses-ws'`)
	f.missing(t, "resp3")
	if store := f.turn(t, "", 4, 4, .006).Store; store == nil || *store {
		t.Fatal("new create did not apply the body transform")
	}
}

func TestWSReloadProxy(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, publicationService)
	var hops atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		if r.Method != http.MethodConnect {
			f.upstream(w, r)
			return
		}
		up, err := net.DialTimeout("tcp", strings.TrimPrefix(f.base, "http://"), time.Second)
		if err != nil {
			t.Error(err)
			return
		}
		defer up.Close()
		client, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		go io.Copy(up, rw)
		io.Copy(client, up)
	}))
	t.Cleanup(proxy.Close)
	f.turn(t, "", 1, 1, .006)
	publishChange(t, f.s, fmt.Sprintf(`INSERT INTO proxies(id,name,proxy_url) VALUES('9403991a-d449-426c-9272-bfad163cbbb5','test','%s');
 UPDATE upstream_credentials SET proxy_id=(SELECT id FROM proxies),updated_at=ag_now()`, proxy.URL))
	f.missing(t, "resp1")
	f.turn(t, "", 2, 2, .006)
	rule := func(host string) {
		t.Helper()
		hosts := `'{` + host + `}'`
		if f.s.SQLite {
			hosts = `'["` + host + `"]'`
		}
		publishChange(t, f.s, `UPDATE proxies SET no_proxy_hosts=`+hosts+`,updated_at=ag_now()`)
	}
	rule("unused.test")
	f.turn(t, "resp2", 2, 3, .006)
	publishChange(t, f.s, `UPDATE proxies SET proxy_url=proxy_url||'/',updated_at=ag_now()`)
	f.turn(t, "resp3", 2, 4, .006)
	publishChange(t, f.s, `UPDATE proxies SET username='fixture',password='fixture',updated_at=ag_now()`)
	f.missing(t, "resp4")
	f.turn(t, "", 3, 5, .006)
	rule("127.0.0.1")
	f.missing(t, "resp5")
	f.turn(t, "", 4, 6, .006)
	if hops.Load() != 2 {
		t.Fatalf("proxy upgrades=%d", hops.Load())
	}
}

func TestWSReloadTransport(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, publicationService)
	original := f.s.Runtime.View().Settings.Upstream.DefaultTransport
	other := map[string]string{"go": "rust", "rust": "go"}[original]
	f.turn(t, "", 1, 1, .006)
	testutil.SetDefaultTransport(t, f.s.DB, f.s.SQLite, other)
	check(t, f.s.Publish(f.ctx))
	f.missing(t, "resp1")
	publishChange(t, f.s, `UPDATE upstream_credentials SET transport_kind='`+original+`',updated_at=ag_now()`)
	f.turn(t, "", 2, 2, .006)
	testutil.SetDefaultTransport(t, f.s.DB, f.s.SQLite, original)
	check(t, f.s.Publish(f.ctx))
	f.turn(t, "resp2", 2, 3, .006)
}

func TestWSReloadOAuth(t *testing.T) {
	t.Parallel()
	f := newWSReload(t, func(t *testing.T, base string) *relay.Service {
		s := fixtureService(t, t.Context(), base, "codex", `{"account_id":"mock-account"}`, true, nil)
		s.TransportSocket = os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
		if s.TransportSocket != "" {
			_, err := s.DB.Exec(`UPDATE upstream_credentials SET transport_kind='rust',updated_at=ag_now()`)
			check(t, err)
		}
		return s
	})
	f.turn(t, "", 1, 1, .006)
	publishChange(t, f.s, `UPDATE oauth_credentials SET label='renamed',updated_at=ag_now(); UPDATE upstream_credentials SET name='renamed',updated_at=ag_now()`)
	f.turn(t, "resp1", 1, 2, .006)
	publishChange(t, f.s, `UPDATE oauth_credentials SET access_token='rotated',refresh_generation=refresh_generation+1,updated_at=ag_now()`)
	saveQuota(t, f.s.DB, "renamed", included())
	check(t, f.s.Reload(f.ctx))
	f.missing(t, "resp2")
	if !f.turn(t, "", 2, 3, .006).rotated {
		t.Fatal("new handshake did not carry the refreshed token")
	}
	publishChange(t, f.s, `UPDATE oauth_credentials SET account_id='other',provider_data='{"account_id":"other"}',updated_at=ag_now()`)
	saveQuota(t, f.s.DB, "renamed", included())
	check(t, f.s.Reload(f.ctx))
	f.missing(t, "resp3")
	if !f.turn(t, "", 3, 4, .006).newAccount {
		t.Fatal("new handshake missed the new account")
	}
	defaults := codex.Provider{}.DefaultSettings()
	publishChange(t, f.s, `INSERT INTO provider_settings(provider_kind,schema_version,settings_value) VALUES('codex',1,'`+string(defaults)+`')`)
	f.turn(t, "resp4", 3, 5, .006)
	publishChange(t, f.s, `UPDATE provider_settings SET settings_value='{"workspace_path":"/fixture","git_remote_url":"https://example.test/project","originator":"test","client_version":"1.0","user_agent":"test"}',revision=revision+1,updated_at=ag_now()`)
	f.missing(t, "resp5")
	f.turn(t, "", 4, 6, .006)
}
