package probe

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestProbe(t *testing.T) {
	exercise(t, testutil.SQLite(t), true)
}

const id = "00000000-0000-4000-8000-000000000123"

func exercise(t *testing.T, db *sql.DB, sqlite bool) {
	var requests atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request")
		}
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), `"model":"wire"`) {
			t.Error("model")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer mock.Close()
	models := `'["wire"]'`
	if !sqlite {
		models = `ARRAY['wire']::text[]`
	}
	seed := `INSERT INTO users(id,display_name,role) VALUES('@id','owner','admin');
 INSERT INTO routing_groups(id,name) VALUES('@id','group');
 INSERT INTO group_identity_registry(id,label,created_at,canonical_group_id) SELECT id,name,created_at,id FROM routing_groups;
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES('@id','access','general','@base');
 INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES('@id','@id','@id','channel');
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES('@id','wire','test',1000000,'1','1','1','1','2026-01-01T00:00:00.000000Z');
 INSERT INTO channel_capabilities(id,channel_id,enabled,operation,auto_disable_allowed,available_models,test_model,test_pricing_model_id) VALUES('@id','@id',TRUE,'responses',TRUE,` + models + `,'wire','@id');
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'x',created_at,channel_id,id FROM channel_capabilities`
	_, err := db.Exec(strings.NewReplacer("@id", id, "@base", mock.URL).Replace(seed))
	must(t, err)
	setProbePolicy(t, db, sqlite, "failure_only", []int{401, 429, 503})
	ctx := t.Context()
	rt := new(routing.Runtime)
	must(t, rt.Reload(ctx, db, sqlite))
	w := New(db, sqlite, rt, "", new(ledger.Pipeline))
	w.Logs = requestlog.New(db, sqlite, w.pipeline)
	cfg, err := settings(db.QueryRow(policySQL))
	must(t, err)
	w.round(ctx, ctx, cfg.Test)
	if requests.Load() != 0 {
		t.Fatal("healthy probe")
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.RunReports(run) }()
	defer func() { cancel(); <-done }()
	w.Report(testBinding(t, w, id), 500, "SECRET_CONFIGURED")
	disabled := func() bool {
		var value bool
		must(t, db.QueryRow(`SELECT auto_disabled FROM channel_capabilities WHERE id=$1`, id).Scan(&value))
		return value
	}
	until := time.Now().Add(3 * time.Second)
	for !disabled() || !rt.Status().Available {
		if time.Now().After(until) {
			t.Fatal("automatic disable not published")
		}
		time.Sleep(5 * time.Millisecond)
	}
	func() {
		for range 128 {
			release, reason, _ := rt.State().Admit(&routing.Key{ID: "foreground"}, "responses")
			if reason != "" {
				t.Fatal(reason)
			}
			defer release()
		}
		w.round(ctx, ctx, cfg.Test)
		if requests.Load() != 0 || !disabled() || w.pipeline.Stats().Committed != 0 || rt.State().Stats(rt.Current()).SkippedProbeRounds != 1 {
			t.Fatalf("saturated round: requests=%d disabled=%t ledger=%+v", requests.Load(), disabled(), w.pipeline.Stats())
		}
	}()
	must(t, w.identity(ctx))
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	stale, err := w.prepare(ctx, id, cfg.Test)
	must(t, err)
	_, err = db.Exec(`UPDATE channel_capabilities SET enabled=FALSE,updated_at=`+now+` WHERE id=$1`, id)
	must(t, err)
	must(t, rt.Publish(ctx, db, sqlite))
	must(t, w.execute(ctx, ctx, stale))
	var facts, receipts, intents int
	must(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_metering_facts WHERE upstream_outcome='not_started'),(SELECT count(*) FROM request_settlements WHERE CAST(cost_amount AS REAL)=0),(SELECT count(*) FROM request_intents)`).Scan(&facts, &receipts, &intents))
	if requests.Load() != 0 || facts != 1 || receipts != 1 || intents != 0 || !disabled() {
		t.Fatalf("stale probe calls=%d facts=%d receipts=%d intents=%d", requests.Load(), facts, receipts, intents)
	}
	_, err = db.Exec(`UPDATE channel_capabilities SET enabled=TRUE,updated_at=`+now+` WHERE id=$1`, id)
	must(t, err)
	must(t, rt.Publish(ctx, db, sqlite))
	must(t, w.probe(ctx, ctx, id, cfg.Test))
	if disabled() || requests.Load() != 1 {
		t.Fatal("not recovered")
	}
	e := latestProbe(t, w)
	if e.Source != "scheduled_test" || e.Outcome != "succeeded" || e.Usage.OutputTokens != 3 || e.TTFTMS != nil {
		t.Fatal(e)
	}
	var count int
	must(t, db.QueryRow(`SELECT count(*) FROM request_logs WHERE id=$1 AND client_kind IS NULL AND session_source IS NULL AND session_id IS NULL`, e.ID).Scan(&count))
	if count != 1 {
		t.Fatal("unexpected client session on scheduled probe")
	}
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE object_type='channel_capability' AND reason NOT LIKE '%SECRET%'`).Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
	cancel()
	<-done
	b := testBinding(t, w, id)
	w.Report(b, 503, "")
	w.Report(b, 503, "")
	if n, _ := w.QueueLoad(); n != 2 {
		t.Fatalf("queued %d reports", n)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- w.transition(ctx, <-w.queue, nil) }()
	}
	must(t, <-results)
	must(t, <-results)
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='auto_disable'`).Scan(&count))
	if count != 2 {
		t.Fatalf("duplicate disable: %d audits", count)
	}
	if !disabled() {
		t.Fatal("status did not disable")
	}
	exerciseTransport(t, w, cfg.Test, mock.URL, &requests)
	_, err = db.Exec(`UPDATE upstream_accesses SET base_url='http://example.invalid' WHERE id=$1`, id)
	if sqlite && err != nil {
		_, err = db.Exec(`UPDATE upstream_accesses SET base_url='http://example.invalid',updated_at=ag_now() WHERE id=$1`, id)
	}
	must(t, err)
	cfg, err = settings(db.QueryRow(policySQL))
	must(t, err)
	if _, err = w.prepare(ctx, id, cfg.Test); err == nil {
		t.Fatal("unsafe plain HTTP")
	}
}

func testBinding(t *testing.T, w *Worker, id string) *routing.DisableBinding {
	t.Helper()
	tx, err := w.db.BeginTx(t.Context(), nil)
	must(t, err)
	defer tx.Rollback()
	cfg, err := settings(tx.QueryRow(policySQL))
	must(t, err)
	bindings, err := routing.DisableBindings(t.Context(), tx, w.sqlite, &cfg, id)
	must(t, err)
	if bindings[id] == nil {
		t.Fatal("missing test binding")
	}
	return bindings[id]
}

func TestDisableQueueBounded(t *testing.T) {
	w := New(nil, true, nil, "", nil)
	b := &routing.DisableBinding{Allowed: true, Policy: routing.DisablePolicy{Enabled: true, Status: []int{503}}}
	_, capacity := w.QueueLoad()
	for range capacity + 1 {
		w.Report(b, 503, "")
	}
	if n, _ := w.QueueLoad(); n != capacity || w.DroppedReports() != 1 {
		t.Fatalf("queued=%d dropped=%d", n, w.DroppedReports())
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { w.Report(b, 503, "") })
	}
	w.StopReports()
	wg.Wait()
	for range capacity {
		<-w.queue
	}
	w.Report(b, 503, "")
	if n, _ := w.QueueLoad(); n != 0 || w.DroppedReports() != 18 {
		t.Fatalf("closed queue=%d dropped=%d", n, w.DroppedReports())
	}
}

func latestProbe(t *testing.T, w *Worker) ledger.Event {
	t.Helper()
	w.Logs.Drain(t.Context())
	var e ledger.Event
	e.Usage = new(ledger.Usage)
	must(t, w.db.QueryRow(`SELECT id,request_source,outcome,coalesce(output_tokens,0),ttft_ms,coalesce(response_model,''),coalesce(cast(cost_amount as text),''),coalesce(cast(upstream_credential_id as text),''),coalesce(error_code,''),coalesce(error_summary,''),usage_state,coalesce(cast(calculated_amount as text),''),coalesce(expected_funding_source,''),coalesce(actual_funding_source,''),upstream_outcome,delivery_outcome,coalesce(upstream_status_code,0) FROM request_logs ORDER BY completed_at DESC LIMIT 1`).Scan(&e.ID, &e.Source, &e.Outcome, &e.Usage.OutputTokens, &e.TTFTMS, &e.ResponseModel, &e.BillableAmount, &e.UpstreamCredentialID, &e.ErrorCode, &e.ErrorSummary, &e.UsageState, &e.CalculatedAmount, &e.ExpectedFundingSource, &e.ActualFundingSource, &e.UpstreamOutcome, &e.DeliveryOutcome, &e.UpstreamStatusCode))
	for _, amount := range []*string{&e.BillableAmount, &e.CalculatedAmount} {
		if strings.Contains(*amount, ".") {
			*amount = strings.TrimSuffix(strings.TrimRight(*amount, "0"), ".")
		}
	}
	if strings.Contains(fmt.Sprint(e), "SECRET") {
		t.Fatal("credential in probe log")
	}
	return e
}

func setProbePolicy(t *testing.T, db *sql.DB, sqlite bool, mode string, codes []int) {
	t.Helper()
	cfg, _, err := forwarding.Parse([]byte(forwarding.Defaults()))
	must(t, err)
	cfg.Test = schedule{Mode: mode, Minutes: 1, Recover: mode != "off", Prompt: "hi"}
	if codes != nil {
		cfg.Disable = routing.DisablePolicy{Enabled: true, Status: codes, Keywords: []string{"configured"}}
	}
	raw, err := json.Marshal(cfg)
	must(t, err)
	now := map[bool]string{true: "ag_now()", false: "now()"}[sqlite]
	_, err = db.Exec(`UPDATE system_settings SET value=$1,updated_at=`+now+` WHERE setting_key='forwarding_policy'`, string(raw))
	must(t, err)
}
