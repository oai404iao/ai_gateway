package probe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestBackgroundLifecycle(t *testing.T) {
	backgroundLifecycle(t, testutil.SQLite(t), true)
}
func TestBackgroundLifecyclePostgres(t *testing.T) {
	backgroundLifecycle(t, testutil.Postgres(t), false)
}

const backgroundCredential = "00000000-0000-4000-8000-000000000127"

func backgroundLifecycle(t *testing.T, db *sql.DB, sqlite bool) {
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	var calls atomic.Int32
	srv := providertest.TrackConnections(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/usage" {
			io.WriteString(w, `{"allowed":true}`)
			return
		}
		n := calls.Add(1)
		if r.URL.Path != "/v1/responses" || r.Header.Get("X-Workspace-ID") != "A" || (n <= 3 && r.Header.Get("Authorization") != "Bearer old") || (n > 3 && r.Header.Get("Authorization") != "Bearer new") {
			t.Error("unexpected route or credential")
		}
		if n == 3 {
			close(entered)
			<-release
		}
		io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	})
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	socket := os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
	svc, exec, observe := backgroundRoute(t, ctx, db, sqlite, srv.URL)
	observe()
	h := svc.Handler()
	closeService := sync.OnceFunc(svc.Close)
	defer closeService()
	post := func() {
		t.Helper()
		res := postBackground(ctx, h)
		if res.Code != 200 {
			t.Fatalf("relay: %d", res.Code)
		}
	}
	w := New(db, sqlite, svc.Runtime, socket, &svc.Ledger)
	must(t, w.identity(ctx))
	schedule := svc.Runtime.Current().Settings.Test
	post()
	for range 2 {
		sender, err := (maintenance.Network{Socket: socket}).Open(ctx, db, nil, srv.URL)
		must(t, err)
		req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/usage", nil)
		must(t, err)
		res, err := sender.RoundTrip(req)
		must(t, err)
		body, err := io.ReadAll(res.Body)
		must(t, res.Body.Close())
		must(t, err)
		if string(body) != `{"allowed":true}` {
			t.Fatal("truncated maintenance response")
		}
	}
	exec(`UPDATE upstream_credentials SET name='renamed',updated_at=@now WHERE id='@cid';UPDATE oauth_credentials SET label='renamed',updated_at=@now`)
	must(t, svc.Publish(ctx))
	must(t, svc.Reload(ctx))
	post()
	exec(`UPDATE channel_capabilities SET auto_disabled=true,auto_disable_reason='failure',auto_disable_at=@now,revision='` + uuid.NewString() + `',updated_at=@now`)
	must(t, svc.Publish(ctx))
	if len(svc.Runtime.View().Routes) != 0 {
		t.Fatal("disabled target still routable")
	}
	done := make(chan error, 1)
	go func() { done <- w.probe(ctx, ctx, id, schedule) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("probe exited: %v", err)
	}
	exec(`UPDATE oauth_credentials SET access_token='new',refresh_generation=refresh_generation+1,updated_at=@now;UPDATE models SET input_unit_price='3',updated_at=@now`)
	must(t, svc.Publish(ctx))
	if err := w.probe(ctx, ctx, id, schedule); !errors.Is(err, provider.ErrUnavailable) {
		t.Errorf("old observation authorized a new probe: %v", err)
	}
	observe()
	resume()
	must(t, <-done)
	if !testBinding(t, w, id).Disabled {
		t.Error("late probe restored a different generation")
	}
	must(t, w.probe(ctx, ctx, id, schedule))
	if testBinding(t, w, id).Disabled {
		t.Fatal("current probe failed to recover disabled route")
	}
	must(t, svc.Drain(ctx))
	var receipts, oldPrice, newPrice, intents int
	must(t, db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE s.cost_amount='0.000005'),
 count(*) FILTER(WHERE s.cost_amount='0.000009'),(SELECT count(*) FROM request_intents)
 FROM request_settlements s JOIN request_metering_facts f ON f.id=s.request_id
 WHERE f.request_source='scheduled_test' AND f.upstream_credential_id=$1`, backgroundCredential).Scan(&receipts, &oldPrice, &newPrice, &intents))
	if receipts != 2 || oldPrice != 1 || newPrice != 1 || intents != 0 {
		t.Fatalf("receipts=%d old=%d new=%d intents=%d", receipts, oldPrice, newPrice, intents)
	}
	srv.Check(t, 1, 2, 3, 1, 4, 5)
	closeService()
	srv.CheckReturned(t, socket)
}

func backgroundRoute(t *testing.T, ctx context.Context, db *sql.DB, sqlite bool, base string) (*relay.Service, func(string), func()) {
	t.Helper()
	socket := os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
	now, groups, wire := "now()", `ARRAY['@id']::uuid[]`, "go"
	if sqlite {
		now, groups = "ag_now()", `'["@id"]'`
	}
	if socket != "" {
		wire = "rust"
	}
	cid := backgroundCredential
	exec := func(query string) {
		t.Helper()
		_, err := db.Exec(strings.NewReplacer("@id", id, "@cid", cid, "@now", now, "@base", base, "@provider", providertest.Kind, "@wire", wire).Replace(query))
		must(t, err)
	}
	seedRoute(t, db, sqlite)
	exec(`INSERT INTO users(id,display_name,role,balance_amount) VALUES('@id','owner','admin','10');
 INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids) VALUES('@id','@id','client','local-parity-only','active',` + groups + `);
 INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) VALUES('@id','wire',@now,'@id');
 UPDATE upstream_accesses SET base_url='@base',provider_kind='@provider',proxy_id=NULL,transport_kind='@wire',updated_at=@now;
 INSERT INTO upstream_credentials(id,name,provider_kind,kind,allowed_base_urls) VALUES('@cid','subscription','@provider','oauth','["@base"]');
 UPDATE upstream_channels SET credential_id='@cid',updated_at=@now;
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,access_token,refresh_token,last_refreshed_at,available_models) VALUES('@provider','{"workspace_id":"A"}','@cid','test','A','old','refresh',@now,'["wire"]');
 UPDATE channel_capabilities SET test_model='wire',test_pricing_model_id='@id',updated_at=@now`)
	setProbePolicy(t, db, sqlite, "global", nil)
	if socket != "" {
		exec(`UPDATE system_settings SET value=` + map[bool]string{true: `json_set(value,'$.upstream.maintenance_transport','rust')`, false: `jsonb_set(value,'{upstream,maintenance_transport}','"rust"')`}[sqlite] + `,updated_at=@now WHERE setting_key='forwarding_policy'`)
	}
	svc := &relay.Service{Runtime: new(routing.Runtime), DB: db, SQLite: sqlite, TransportSocket: socket}
	observe := func() {
		t.Helper()
		tx, err := db.Begin()
		must(t, err)
		defer tx.Rollback()
		var rev string
		must(t, tx.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, cid).Scan(&rev))
		must(t, quota.Apply(ctx, tx, sqlite, cid, rev, provider.QuotaSnapshot{ObservedAt: time.Now(), Funding: []provider.FundingSource{{ID: "plan", Kind: "subscription", Availability: "available"}}}, time.Now().Add(time.Hour)))
		must(t, tx.Commit())
		must(t, svc.Runtime.Publish(ctx, db, sqlite))
	}
	return svc, exec, observe
}

func postBackground(ctx context.Context, h http.Handler) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", strings.NewReader(`{"model":"wire","input":"hi"}`))
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, r)
	return res
}

func TestTruncatedProbeRejection(t *testing.T) {
	db := testutil.SQLite(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":`)
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, _, observe := backgroundRoute(t, ctx, db, true, srv.URL)
	observe()
	h := svc.Handler()
	defer svc.Close()
	w := New(db, true, svc.Runtime, svc.TransportSocket, &svc.Ledger)
	must(t, w.identity(ctx))
	start := time.Now()
	if err := w.probe(ctx, ctx, id, svc.Runtime.Current().Settings.Test); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated probe: %v", err)
	}
	d := svc.Runtime.ChannelDecisions(id)
	if len(d) != 1 || d[0].Reason != "rate_limit" || d[0].RetryAt == nil || d[0].RetryAt.Before(start.Add(120*time.Second)) {
		t.Fatalf("lost Retry-After: %+v", d)
	}
	if res := postBackground(ctx, h); res.Code != 503 || calls.Load() != 1 {
		t.Fatalf("relay status=%d calls=%d", res.Code, calls.Load())
	}
	must(t, svc.Drain(ctx))
}

func TestTruncatedProbeDisablesByStatus(t *testing.T) {
	db := testutil.SQLite(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":`)
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, _, observe := backgroundRoute(t, ctx, db, true, srv.URL)
	setProbePolicy(t, db, true, "global", []int{503})
	observe()
	w := New(db, true, svc.Runtime, svc.TransportSocket, &svc.Ledger)
	must(t, w.identity(ctx))
	if err := w.probe(ctx, ctx, id, svc.Runtime.Current().Settings.Test); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated probe: %v", err)
	}
	w.StopReports()
	w.RunReports(ctx)
	var disabled bool
	var audits int
	must(t, db.QueryRow(`SELECT auto_disabled, (SELECT count(*) FROM audit_logs WHERE action='auto_disable' AND object_id=$1) FROM channel_capabilities WHERE id=$1`, id).Scan(&disabled, &audits))
	if !disabled || audits != 1 {
		t.Fatalf("truncated 503: auto_disabled=%t audits=%d", disabled, audits)
	}
}

func TestReauthorizeDuring401Postgres(t *testing.T) {
	for _, source := range []string{"client", "scheduled_test"} {
		t.Run(source, func(t *testing.T) {
			reauthorizeDuring401(t, testutil.Postgres(t), source)
		})
	}
}

func reauthorizeDuring401(t *testing.T, db *sql.DB, source string) {
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	var calls atomic.Int32
	srv := providertest.TrackConnections(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer old" {
			t.Error("unexpected token")
		}
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"code":"invalid_token"}}`)
	})
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, _, observe := backgroundRoute(t, ctx, db, false, srv.URL)
	observe()
	h := svc.Handler()
	defer svc.Close()
	w := New(db, false, svc.Runtime, svc.TransportSocket, &svc.Ledger)
	must(t, w.identity(ctx))
	dispatch := func() error {
		if source == "scheduled_test" {
			return w.probe(ctx, ctx, id, svc.Runtime.Current().Settings.Test)
		}
		if res := postBackground(ctx, h); res.Code != 401 {
			return fmt.Errorf("relay status %d", res.Code)
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- dispatch() }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("request not sent: %v", err)
	}
	tx, err := routing.BeginWrite(routing.WithRuntime(ctx, svc.Runtime), db, nil)
	must(t, err)
	defer tx.Rollback()
	var pid int
	must(t, tx.QueryRowContext(tx.SQL, `UPDATE oauth_credentials SET refresh_token='replacement',refresh_generation=refresh_generation+1,
 reauth_required=false,updated_at=now() WHERE credential_id=$1 RETURNING pg_backend_pid()`, backgroundCredential).Scan(&pid))
	resume()
	var waiting bool
	for stop := time.Now().Add(3 * time.Second); !waiting && time.Now().Before(stop); {
		must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
 AND wait_event_type='Lock' AND query LIKE 'UPDATE oauth_credentials%' AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting))
	}
	if !waiting {
		t.Fatal("old 401 did not wait on the reauthorization transaction")
	}
	must(t, routing.Commit(tx.SQL, tx))
	must(t, <-done)
	check := func(n int32, reauth bool) {
		t.Helper()
		var flagged bool
		var receipts, intents int
		must(t, db.QueryRow(`SELECT reauth_required,
 (SELECT count(*) FROM request_settlements s JOIN request_metering_facts f ON f.id=s.request_id
 WHERE f.request_source=$1 AND f.upstream_status_code=401 AND s.cost_amount=0),
 (SELECT count(*) FROM request_intents) FROM oauth_credentials WHERE refresh_generation=1 AND access_token='old'`, source).Scan(&flagged, &receipts, &intents))
		if calls.Load() != n || flagged != reauth || receipts != int(n) || intents != 0 {
			t.Fatalf("upstream=%d reauth=%t receipts=%d intents=%d", calls.Load(), flagged, receipts, intents)
		}
	}
	check(1, false)
	observe()
	must(t, dispatch())
	check(2, true)
	must(t, svc.Drain(ctx))
}

func TestStopScheduledProbes(t *testing.T) {
	db := testutil.Postgres(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, exec, observe := backgroundRoute(t, ctx, db, false, srv.URL)
	exec(`INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES('00000000-0000-4000-8000-000000000128','@id','@id','@cid','second');
 INSERT INTO channel_capabilities(id,channel_id,enabled,operation,available_models,test_model,test_pricing_model_id)
 SELECT id,id,TRUE,'responses',ARRAY['wire']::text[],'wire','@id' FROM upstream_channels WHERE name='second';
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'second',@now,channel_id,id FROM channel_capabilities WHERE id<>'@id';
 UPDATE channel_capabilities SET auto_disabled=true,auto_disable_reason='failure',auto_disable_at=@now,updated_at=@now`)
	observe()
	worker := New(db, false, svc.Runtime, svc.TransportSocket, &svc.Ledger)
	work, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); worker.round(work, ctx, svc.Runtime.Current().Settings.Test) }()
	select {
	case <-done:
		t.Fatal("no probe dispatched")
	case <-entered:
	}
	stop()
	close(release)
	<-done
	var receipts, disabled, intents int
	must(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_settlements WHERE cost_amount='0.000005'),(SELECT count(*) FROM channel_capabilities WHERE auto_disabled),(SELECT count(*) FROM request_intents)`).Scan(&receipts, &disabled, &intents))
	t.Logf("SQL paid receipts=%d disabled=%d intents=%d calls=%d", receipts, disabled, intents, calls.Load())
	if receipts != 1 || disabled != 2 || intents != 0 || calls.Load() != 1 {
		t.Fatal("sent probe interrupted, changed health, or next probe dispatched")
	}
}

func TestStopAfterProbePermit(t *testing.T) {
	db := testutil.Postgres(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, exec, observe := backgroundRoute(t, ctx, db, false, srv.URL)
	exec(`UPDATE channel_capabilities SET auto_disabled=true,auto_disable_reason='failure',auto_disable_at=@now,updated_at=@now`)
	observe()
	svc.Handler()
	defer svc.Close()
	w := New(db, false, svc.Runtime, svc.TransportSocket, &svc.Ledger)
	work, stop := context.WithCancel(ctx)
	defer stop()
	var confirmed bool
	w.testAfterPermit = func() { confirmed = true; svc.BeginDrain(); stop() }
	w.round(work, ctx, svc.Runtime.Current().Settings.Test)
	var state string
	var n, active, disabled int
	must(t, db.QueryRow(`SELECT f.upstream_outcome,(SELECT count(*) FROM request_settlements WHERE cost_amount='0.000005'),(SELECT count(*) FROM request_intents),(SELECT count(*) FROM channel_capabilities WHERE auto_disabled) FROM request_metering_facts f`).Scan(&state, &n, &active, &disabled))
	t.Logf("confirmed before stop=%t active.Err=%v calls=%d SQL upstream_outcome=%s paid_receipts=%d intents=%d disabled=%d", confirmed, ctx.Err(), calls.Load(), state, n, active, disabled)
	if !confirmed || state != "completed" || ctx.Err() != nil || n != 1 || active != 0 || disabled != 1 || calls.Load() != 1 {
		t.Fatal("successful final permit should allow this attempt under active context")
	}
}

func TestScheduleModes(t *testing.T) {
	scheduleModes(t, testutil.SQLite(t), true)
}
func TestScheduleModesPostgres(t *testing.T) { scheduleModes(t, testutil.Postgres(t), false) }

func scheduleModes(t *testing.T, db *sql.DB, sqlite bool) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(srv.URL))
	svc, exec, observe := backgroundRoute(t, ctx, db, sqlite, srv.URL)
	models := map[bool]string{true: `'["wire"]'`, false: `ARRAY['wire']::text[]`}[sqlite]
	exec(`INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES('00000000-0000-4000-8000-000000000128','@id','@id','@cid','second');
 INSERT INTO channel_capabilities(id,channel_id,enabled,operation,available_models,test_model,test_pricing_model_id,auto_disabled,auto_disable_reason,auto_disable_at)
 SELECT id,id,TRUE,'responses',` + models + `,'wire','@id',TRUE,'failure',@now FROM upstream_channels WHERE name='second';
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'second',@now,channel_id,id FROM channel_capabilities WHERE id<>'@id'`)
	observe()
	handler := svc.Handler()
	defer svc.Close()
	w := New(db, sqlite, svc.Runtime, svc.TransportSocket, &svc.Ledger)
	write := func(mode string, body int64) {
		t.Helper()
		cfg, _, err := forwarding.Parse([]byte(forwarding.Defaults()))
		must(t, err)
		cfg.Test.Mode = mode
		cfg.Limits.Body = body
		raw, err := json.Marshal(cfg)
		must(t, err)
		now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
		_, err = db.Exec(`UPDATE system_settings SET value=$1,updated_at=`+now+` WHERE setting_key='forwarding_policy'`, string(raw))
		must(t, err)
	}
	change := func(mode string) schedule {
		t.Helper()
		write(mode, 128<<20)
		must(t, svc.Publish(ctx))
		return svc.Runtime.Current().Settings.Test
	}
	assert := func(stage string, n, events int) {
		t.Helper()
		var intents, facts, paid, disabled int
		must(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_intents),(SELECT count(*) FROM request_metering_facts WHERE request_source='scheduled_test'),(SELECT count(*) FROM request_settlements WHERE cost_amount='0.000005'),(SELECT count(*) FROM channel_capabilities WHERE auto_disabled)`).Scan(&intents, &facts, &paid, &disabled))
		t.Logf("%s calls=%d intents=%d facts=%d paid=%d disabled=%d", stage, calls.Load(), intents, facts, paid, disabled)
		if int(calls.Load()) != n || intents != 0 || facts != events || paid != n || disabled != 1 {
			t.Fatal("unexpected scheduled probe or settlement")
		}
	}
	off := change("off")
	for range 3 {
		w.round(ctx, ctx, off)
	}
	assert("off x3", 0, 0)
	failures := change("failure_only")
	w.round(ctx, ctx, failures)
	assert("failure_only", 1, 1)
	global := change("global")
	w.round(ctx, ctx, global)
	assert("global", 3, 3)
	stale, err := w.prepare(ctx, id, global)
	must(t, err)
	prepared, err := w.prepare(ctx, id, global)
	must(t, err)
	change("off")
	w.round(ctx, ctx, global)
	if !errors.Is(w.execute(ctx, ctx, prepared), unsafeTarget) {
		t.Fatal("admitted after off")
	}
	assert("expired timer and prepared before off", 3, 3)
	svc.Runtime.State().SetInputLimit(128 << 20)
	active := svc.Runtime.View()
	write("global", 1+(128<<20))
	if err := svc.Reload(ctx); !errors.Is(err, routing.ErrInputLimit) || svc.Runtime.View() != active || active.Settings.Test.Mode != "off" {
		t.Fatalf("expected retained off snapshot: %v", err)
	}
	w.round(ctx, ctx, global)
	if _, err = w.prepare(ctx, id, global); !errors.Is(err, unsafeTarget) {
		t.Fatal("prepared against unpublished global")
	}
	if !errors.Is(w.execute(ctx, ctx, stale), unsafeTarget) {
		t.Fatal("admitted against unpublished global")
	}
	assert("failed reload retains off", 3, 3)
	global = change("global")
	a, err := w.prepare(ctx, id, global)
	must(t, err)
	dispatch := a.dispatch
	a.dispatch = func(send context.Context) (*http.Response, error) { change("off"); return dispatch(send) }
	must(t, w.execute(ctx, ctx, a))
	assert("off after intent, before permit", 3, 4)
	global = change("global")
	w.testAfterPermit = func() { change("off") }
	w.round(ctx, ctx, global)
	assert("off after permit", 4, 5)
	write("global", 1+(128<<20))
	if err := svc.Reload(ctx); !errors.Is(err, routing.ErrInputLimit) {
		t.Fatal(err)
	}
	if res := postBackground(ctx, handler); res.Code != 200 || calls.Load() != 5 {
		t.Fatalf("ordinary dispatch under retained off: %d calls=%d", res.Code, calls.Load())
	}
	must(t, svc.Drain(ctx))
}
