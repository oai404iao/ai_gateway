package relay_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const (
	retireCreate = `{"type":"response.create","model":"client-model"}`
	retireResume = `{"type":"response.create","model":"client-model","previous_response_id":"first"}`
	retireDone   = `{"type":"response.completed","response":{"id":"first","usage":{"input_tokens":4,"output_tokens":1}}}`
	revokeFirst  = `UPDATE api_keys SET status='disabled',updated_at=ag_now() WHERE name='parity'`
)

type retirementEvent struct {
	number   int32
	conn     *websocket.Conn
	kind     string
	previous string
	body     string
	header   http.Header
}

type retirementWS struct {
	*relay.Service
	ctx                 context.Context
	url                 string
	events              chan retirementEvent
	handshakes, creates atomic.Int32
}

func (f *retirementWS) upstream(w http.ResponseWriter, r *http.Request) {
	n := f.handshakes.Add(1)
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	for {
		_, frame, err := c.Read(f.ctx)
		if err != nil {
			f.events <- retirementEvent{number: n, kind: "closed"}
			return
		}
		var msg struct {
			Type     string `json:"type"`
			Previous string `json:"previous_response_id"`
		}
		if json.Unmarshal(frame, &msg) == nil && msg.Type == "response.create" {
			f.creates.Add(1)
		}
		f.events <- retirementEvent{n, c, msg.Type, msg.Previous, string(frame), r.Header}
	}
}

func newRetirementWS(t *testing.T, service func(*testing.T, string) *relay.Service) *retirementWS {
	t.Helper()
	return startRetirementWS(t, service, func(*relay.Service) {})
}

func startRetirementWS(t *testing.T, service func(*testing.T, string) *relay.Service, setup func(*relay.Service)) *retirementWS {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	t.Cleanup(cancel)
	f := &retirementWS{ctx: ctx, events: make(chan retirementEvent, 16)}
	up := httptest.NewServer(http.HandlerFunc(f.upstream))
	t.Cleanup(up.Close)
	f.Service = service(t, up.URL)
	_, err := f.DB.Exec(`INSERT INTO users(id,email,display_name,role,status,balance_amount) VALUES($1,'second@example.test','Second','user','active','10')`, uuid.NewString())
	check(t, err)
	_, err = f.DB.Exec(`INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids) SELECT $1,u.id,'second','second-local','active',k.allowed_group_ids FROM api_keys k JOIN users u ON u.email='second@example.test'`, uuid.NewString())
	check(t, err)
	check(t, f.Runtime.Reload(ctx, f.DB, f.SQLite))
	route := f.Runtime.Current().Routes[[2]string{"responses-ws", "client-model"}]
	if route == nil || len(route.Candidates) != 1 || (route.Candidates[0].Transport == "rust") != (os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET") != "") {
		t.Fatal("unexpected WebSocket transport")
	}
	setup(f.Service)
	server := httptest.NewServer(f.Handler())
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		f.Close()
		f.Logs.Drain(context.Background())
	})
	f.url = "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/responses"
	if v := f.Load().WebSocket; v.Capacity != 128 || v.IdleTimeout != 300*time.Second || v.MaxAge != 3300*time.Second {
		t.Fatalf("not production defaults: %+v", v)
	}
	return f
}

func (f *retirementWS) dial(t *testing.T, key string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.Dial(f.ctx, f.url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	check(t, err)
	t.Cleanup(func() { c.CloseNow() })
	return c
}
func (f *retirementWS) send(t *testing.T, c *websocket.Conn, msg string) {
	t.Helper()
	check(t, c.Write(f.ctx, websocket.MessageText, []byte(msg)))
}
func (f *retirementWS) expect(t *testing.T, c *websocket.Conn, want string) {
	t.Helper()
	_, b, err := c.Read(f.ctx)
	check(t, err)
	if !strings.Contains(string(b), want) {
		t.Fatalf("want %s, got %s", want, b)
	}
}
func (f *retirementWS) event(t *testing.T, n int32, kind, prev string) *websocket.Conn {
	t.Helper()
	return f.message(t, n, kind, prev).conn
}

func (f *retirementWS) message(t *testing.T, n int32, kind, prev string) retirementEvent {
	t.Helper()
	select {
	case v := <-f.events:
		check(t, f.ctx.Err())
		if v.number != n || v.kind != kind || v.previous != prev {
			t.Fatalf("unexpected upstream #%d %s previous=%s, want #%d %s previous=%s", v.number, v.kind, v.previous, n, kind, prev)
		}
		t.Logf("upstream #%d %s previous=%s", v.number, v.kind, v.previous)
		return v
	case <-time.After(3 * time.Second):
		t.Fatalf("missing #%d %s: %+v", n, kind, f.Load().WebSocket)
		return retirementEvent{}
	}
}
func (f *retirementWS) stats(t *testing.T, idle, leased int, discarded uint64, handshakes, creates int32) {
	t.Helper()
	for f.Load().WebSocket.Leased > leased && f.ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	check(t, f.ctx.Err())
	v := f.Load().WebSocket
	if v.Idle != idle || v.Leased != leased || v.Discarded != discarded || f.handshakes.Load() != handshakes || f.creates.Load() != creates {
		t.Fatalf("pool=%+v handshakes=%d creates=%d", v, f.handshakes.Load(), f.creates.Load())
	}
	t.Logf("idle=%d leased=%d discarded=%d handshakes=%d creates=%d", v.Idle, v.Leased, v.Discarded, handshakes, creates)
}
func (f *retirementWS) turn(t *testing.T, c *websocket.Conn, n int32, req, prev, reply string) {
	t.Helper()
	f.send(t, c, req)
	up := f.event(t, n, "response.create", prev)
	f.send(t, up, reply)
	f.expect(t, c, reply)
}

func TestWSRetireSubject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql, reply, denied string }{
		{"revoke", revokeFirst, retireDone, "invalid_api_key"},
		{"rotate-unclaimed", `UPDATE api_keys SET secret_value='changed-local',updated_at=ag_now() WHERE name='parity'`, strings.Replace(retireDone, `"id":"first",`, "", 1), "invalid_api_key"},
		{"narrow", `UPDATE api_keys SET allowed_group_ids='[]',updated_at=ag_now() WHERE name='parity'`, retireDone, "model_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetirementWS(t, publicationService)
			a, b := f.dial(t, "local-parity-only"), f.dial(t, "second-local")
			f.turn(t, a, 1, retireCreate, "", tc.reply)
			f.turn(t, b, 2, retireCreate, "", retireDone)
			f.stats(t, 2, 0, 0, 2, 2)
			publishChange(t, f.Service, `UPDATE users SET display_name='Renamed',updated_at=ag_now() WHERE email='parity@example.test'`)
			f.stats(t, 2, 0, 0, 2, 2)
			publishChange(t, f.Service, tc.sql)
			f.stats(t, 1, 0, 1, 2, 2)
			f.event(t, 1, "closed", "")
			f.send(t, a, retireResume)
			f.expect(t, a, tc.denied)
			f.turn(t, b, 2, retireResume, "first", strings.Replace(retireDone, "first", "second", 1))
			f.stats(t, 1, 0, 1, 2, 3)
			publishChange(t, f.Service, `UPDATE upstream_accesses SET enabled=FALSE,updated_at=ag_now()`)
			f.event(t, 2, "closed", "")
			f.stats(t, 0, 0, 2, 2, 3)
		})
	}
}

func TestWSRetireExpiry(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, publicationService)
	hosts, extra := `ARRAY['127.0.0.1']`, `ARRAY['127.0.0.1','unused.test']`
	if f.SQLite {
		hosts, extra = `json_array('127.0.0.1')`, `json_array('127.0.0.1','unused.test')`
	}
	publishChange(t, f.Service, `INSERT INTO proxies(id,name,proxy_url,no_proxy_hosts) SELECT id,'bypassed','http://127.0.0.1:1',`+hosts+` FROM upstream_credentials;
		UPDATE upstream_credentials SET proxy_id=id,updated_at=ag_now()`)
	a, b := f.dial(t, "local-parity-only"), f.dial(t, "second-local")
	f.turn(t, a, 1, retireCreate, "", retireDone)
	f.turn(t, b, 2, retireCreate, "", retireDone)
	f.stats(t, 2, 0, 0, 2, 2)
	deadline := time.Now().UTC().Add(time.Second).Truncate(time.Microsecond)
	publishChange(t, f.Service, `UPDATE proxies SET no_proxy_hosts=`+extra+`,updated_at=ag_now();
		UPDATE api_keys SET expires_at='`+deadline.Format("2006-01-02T15:04:05.000000Z")+`',updated_at=ag_now() WHERE name='parity'`)
	f.stats(t, 2, 0, 0, 2, 2)
	gen := f.Runtime.Current().Generation
	f.event(t, 1, "closed", "")
	if time.Now().Before(deadline) || f.Runtime.Current().Generation != gen {
		t.Fatal("not natural expiry")
	}
	f.stats(t, 1, 0, 1, 2, 2)
	f.send(t, a, retireResume)
	f.expect(t, a, "invalid_api_key")
	f.turn(t, b, 2, retireResume, "first", strings.Replace(retireDone, "first", "second", 1))
	f.stats(t, 1, 0, 1, 2, 3)
}

func TestWSRetireOAuthExpiry(t *testing.T) {
	t.Parallel()
	var deadline time.Time
	f := newRetirementWS(t, func(t *testing.T, base string) *relay.Service {
		s := fixtureService(t, t.Context(), base, "codex", `{"account_id":"mock-account"}`, true, nil)
		s.TransportSocket = os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
		if s.TransportSocket != "" {
			_, err := s.DB.Exec(`UPDATE upstream_credentials SET transport_kind='rust',updated_at=ag_now()`)
			check(t, err)
		}
		deadline = time.Now().UTC().Add(1500 * time.Millisecond).Truncate(time.Microsecond)
		_, err := s.DB.Exec(`UPDATE oauth_credentials SET access_token_expires_at=$1,updated_at=ag_now()`, deadline.Format("2006-01-02T15:04:05.000000Z"))
		check(t, err)
		saveQuota(t, s.DB, "relay", included())
		return s
	})
	a := f.dial(t, "local-parity-only")
	f.turn(t, a, 1, retireCreate, "", retireDone)
	f.stats(t, 1, 0, 0, 1, 1)
	b := f.dial(t, "second-local")
	f.send(t, b, retireCreate)
	up := f.event(t, 2, "response.create", "")
	f.event(t, 1, "closed", "")
	if time.Now().Before(deadline) {
		t.Fatal("early expiry")
	}
	f.stats(t, 0, 1, 1, 2, 2)
	f.send(t, up, retireDone)
	f.expect(t, b, retireDone)
	f.event(t, 2, "closed", "")
	f.stats(t, 0, 0, 2, 2, 2)
}

func TestWSRetireOnlyAfterPublication(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, publicationService)
	a := f.dial(t, "local-parity-only")
	f.turn(t, a, 1, retireCreate, "", retireDone)
	f.stats(t, 1, 0, 0, 1, 1)
	old := f.Runtime.Current()
	_, err := f.DB.Exec(`INSERT INTO proxies(id,name,proxy_url) VALUES($1,'broken','http://')`, uuid.NewString())
	check(t, err)
	if err = f.Reload(f.ctx); err == nil || f.Runtime.View() != old || f.Runtime.Status().LastError != "snapshot_load" {
		t.Fatalf("failed snapshot replaced current view: %v", err)
	}
	f.stats(t, 1, 0, 0, 1, 1)
	var end func(routing.ChangeOutcome)
	f.Runtime.SetReconciler(func(s *routing.Snapshot) {
		f.State.Reconcile(s)
		if s != old {
			end = f.Runtime.BeginChange()
		}
	})
	now := "now()"
	if f.SQLite {
		now = "ag_now()"
	}
	_, err = f.DB.Exec(`UPDATE proxies SET enabled=FALSE,updated_at=` + now + `; UPDATE api_keys SET status='disabled',updated_at=` + now)
	check(t, err)
	if err = f.Reload(f.ctx); !errors.Is(err, routing.ErrPending) || f.Runtime.Current() != old || end == nil {
		t.Fatalf("publication was not discarded: %v", err)
	}
	_, err = f.DB.Exec(`UPDATE api_keys SET status='active',updated_at=` + now)
	check(t, err)
	end(routing.NotCommitted)
	f.Runtime.SetReconciler(f.State.Reconcile)
	f.turn(t, a, 1, retireResume, "first", strings.Replace(retireDone, "first", "second", 1))
	f.stats(t, 1, 0, 0, 1, 2)
	publishChange(t, f.Service, revokeFirst)
	f.event(t, 1, "closed", "")
	f.stats(t, 0, 0, 1, 1, 2)
}

func (f *retirementWS) receipt(t *testing.T, outcome string, amount float64) {
	t.Helper()
	check(t, f.Drain(f.ctx))
	var receipts, facts, intents int
	var got string
	var cost, used, balance float64
	check(t, f.DB.QueryRow(`SELECT (SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_metering_facts),(SELECT count(*) FROM request_intents),
 m.outcome||'/'||m.upstream_outcome||'/'||m.delivery_outcome,r.cost_amount,k.quota_used_amount,u.balance_amount
 FROM request_metering_facts m JOIN request_settlements r ON r.request_id=m.id JOIN api_keys k ON m.api_key_id=k.id JOIN users u ON m.user_id=u.id JOIN upstream_credentials c ON c.id=m.upstream_credential_id
 WHERE k.name='parity' AND u.email='parity@example.test' AND c.name='parity' AND m.input_tokens=4 AND m.output_tokens=1`).Scan(&receipts, &facts, &intents, &got, &cost, &used, &balance))
	if receipts != 1 || facts != 1 || intents != 0 || got != outcome || cost != amount || used != amount || balance != 10-amount {
		t.Fatalf("receipts=%d facts=%d intents=%d outcome=%s cost=%g used=%g balance=%g", receipts, facts, intents, got, cost, used, balance)
	}
	t.Logf("original owner: receipts=%d facts=%d intents=%d outcome=%s cost=%g used=%g balance=%g", receipts, facts, intents, got, cost, used, balance)
}

func TestWSRetireActive(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, publicationService)
	a := f.dial(t, "local-parity-only")
	f.send(t, a, retireCreate)
	up := f.event(t, 1, "response.create", "")
	f.send(t, up, `{"type":"response.created","response":{"id":"first"}}`)
	f.expect(t, a, "response.created")
	publishChange(t, f.Service, revokeFirst+`;UPDATE models SET input_unit_price='9',updated_at=ag_now()`)
	publishChange(t, f.Service, `UPDATE api_keys SET status='active',updated_at=ag_now() WHERE name='parity'`)
	f.stats(t, 0, 1, 0, 1, 1)
	f.send(t, up, retireDone)
	f.expect(t, a, retireDone)
	f.event(t, 1, "closed", "")
	f.stats(t, 0, 0, 1, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	f.send(t, a, retireResume)
	f.expect(t, a, "previous_response_not_found")
	f.turn(t, a, 2, retireCreate, "", strings.Replace(retireDone, "first", "fresh", 1))
	f.stats(t, 1, 0, 1, 2, 2)
}

func (f *retirementWS) interrupt(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	a := f.dial(t, "local-parity-only")
	f.send(t, a, retireCreate)
	up := f.event(t, 1, "response.create", "")
	f.send(t, up, `{"type":"response.created","response":{"id":"first"}}`)
	f.expect(t, a, "response.created")
	f.send(t, a, `{"type":"response.interrupt","response_id":"first"}`)
	f.event(t, 1, "response.interrupt", "")
	return a, up
}
func TestWSRetireBeforeACK(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, singleSlotService)
	a, up := f.interrupt(t)
	f.send(t, up, retireDone)
	f.expect(t, a, retireDone)
	f.send(t, a, retireResume)
	first := make(chan string, 1)
	go func() { _, b, _ := a.Read(f.ctx); first <- string(b) }()
	check(t, a.Ping(f.ctx))
	inputUsage(t, f.Service, int64(len(retireResume)), 1, 0)
	for f.Load().Routing.InFlight != 0 && f.ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, f.ctx.Err())
	publishChange(t, f.Service, revokeFirst)
	f.stats(t, 0, 1, 0, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	if l := f.Load(); l.Routing.InFlight != 0 || l.Routing.Requests != 1 || l.Draining != 0 {
		t.Fatal(l)
	}
	const ack = `{"type":"response.interrupt.failed","response_id":"first"}`
	f.send(t, up, ack)
	if msg := <-first; msg != ack {
		t.Fatalf("missing ACK: %s", msg)
	}
	f.expect(t, a, "invalid_api_key")
	f.event(t, 1, "closed", "")
	drainInterruptSession(t, f.ctx, f.Service)
	inputUsage(t, f.Service, 0, 1, 0)
	f.stats(t, 0, 0, 1, 1, 1)
	f.receipt(t, "succeeded/completed/delivered", .006)
	if l := f.Load(); l.Routing.InFlight != 0 || l.Routing.Requests != 1 || l.Draining != 0 {
		t.Fatal(l)
	}
}

func TestWSRebindDuringHandoff(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, publicationService)
	a, up := f.interrupt(t)
	b := f.dial(t, "local-parity-only")
	f.send(t, up, retireDone)
	f.expect(t, a, retireDone)
	for f.Load().Routing.InFlight != 0 && f.ctx.Err() == nil {
		runtime.Gosched()
	}
	check(t, f.ctx.Err())
	now := "now()"
	if f.SQLite {
		now = "ag_now()"
	}
	_, err := f.DB.Exec(`UPDATE api_keys SET user_id=(SELECT id FROM users WHERE email='second@example.test'),updated_at=` + now + ` WHERE name='parity'`)
	check(t, err)
	f.send(t, b, retireResume)
	reply := make(chan string, 1)
	go func() { _, msg, _ := b.Read(f.ctx); reply <- string(msg) }()
	check(t, b.Ping(f.ctx))
	inputUsage(t, f.Service, int64(len(retireResume)), 1, 0)
	if l := f.Load(); l.Routing.Requests != 1 || l.Routing.InFlight != 0 || l.WebSocket.Leased != 1 {
		t.Fatalf("waiting for ACK: %+v", l)
	}
	check(t, f.Reload(f.ctx))
	if msg := <-reply; !strings.Contains(msg, `"status":401`) || !strings.Contains(msg, `"invalid_api_key"`) {
		t.Fatalf("rebound subject: %s", msg)
	}
	f.send(t, up, `{"type":"response.interrupt.failed","response_id":"first"}`)
	f.expect(t, a, "response.interrupt.failed")
	f.event(t, 1, "closed", "")
	f.stats(t, 0, 0, 1, 1, 1)
	if v := f.Load().Routing; v.Requests != 1 || v.InFlight != 0 {
		t.Fatal(v)
	}
	f.receipt(t, "succeeded/completed/delivered", .006)
}

func (f *retirementWS) disconnectAwaitingACK(t *testing.T) *websocket.Conn {
	t.Helper()
	a, up := f.interrupt(t)
	f.send(t, up, `{"type":"response.incomplete","response":{"id":"first","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":4,"output_tokens":1}}}`)
	f.expect(t, a, "response.incomplete")
	check(t, a.Close(websocket.StatusNormalClosure, ""))
	waitForDrain(t, f.Service)
	inputUsage(t, f.Service, int64(len(retireCreate)), 1, 0)
	return up
}

func TestWSRetireDuringDrain(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, func(t *testing.T, base string) *relay.Service {
		s := singleSlotService(t, base)
		s.MaxDownstreamWS = 1
		return s
	})
	up := f.disconnectAwaitingACK(t)
	t.Logf("after disconnect: %+v", f.Load().WebSocket)
	b := f.dial(t, "second-local")
	publishChange(t, f.Service, revokeFirst)
	f.send(t, b, retireCreate)
	f.expect(t, b, "gateway_busy")
	f.stats(t, 0, 1, 0, 1, 1)
	f.send(t, up, `{"type":"response.interrupt.accepted","response_id":"first"}`)
	f.event(t, 1, "closed", "")
	drainInterruptSession(t, f.ctx, f.Service)
	f.stats(t, 0, 0, 1, 1, 1)
	f.receipt(t, "cancelled/interrupted/disconnected", 0)
	inputUsage(t, f.Service, 0, 1, 0)
	if l := f.Load(); l.WebSocket.Sessions != 0 || l.WebSocket.RejectedSessions != 0 || l.Draining != 0 || l.DrainStops["interrupted"] != 1 || l.Routing.InFlight != 0 || l.Routing.Requests != 1 || l.Routing.RejectedFull != 1 {
		t.Fatal(l)
	}
}

func TestWSShutdownDuringDrain(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, singleSlotService)
	f.disconnectAwaitingACK(t)
	if l := f.Load(); l.WebSocket.Sessions != 0 || l.WebSocket.Leased != 1 {
		t.Fatal(l)
	}
	f.Close()
	inputUsage(t, f.Service, 0, 1, 0)
	l := f.Load()
	t.Logf("shutdown: downstream=%d leased=%d inFlight=%d stops=%v committed=%d", l.WebSocket.Sessions, l.WebSocket.Leased, l.Routing.InFlight, l.DrainStops, l.Ledger.Committed)
	if l.WebSocket.Sessions != 0 || l.WebSocket.Leased != 0 || l.Draining != 0 || l.DrainStops["shutdown"] != 1 || l.Routing.InFlight != 0 || l.Ledger.Committed != 1 {
		t.Fatal(l)
	}
}

func TestWSRetireCollision(t *testing.T) {
	t.Parallel()
	f := newRetirementWS(t, publicationService)
	a, up := f.interrupt(t)
	f.send(t, up, retireDone)
	f.expect(t, a, retireDone)
	b := f.dial(t, "local-parity-only")
	f.turn(t, b, 2, retireCreate, "", retireDone)
	f.stats(t, 1, 1, 0, 2, 2)
	f.send(t, b, retireResume)
	f.expect(t, b, "previous_response_not_found")
	f.send(t, up, `{"type":"response.interrupt.failed","response_id":"first"}`)
	f.expect(t, a, "response.interrupt.failed")
	f.event(t, 2, "closed", "")
	f.send(t, a, retireResume)
	f.expect(t, a, "previous_response_not_found")
	f.stats(t, 1, 0, 1, 2, 2)
}
