package probe

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestProbe(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "gateway.sqlite"))
	must(t, err)
	defer db.Close()
	exercise(t, db, true)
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
 INSERT INTO upstream_accesses(id,name,connector_kind,base_url) VALUES('@id','access','general','@base');
 INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES('@id','@id','@id','channel');
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES('@id','wire','test',1000000,'1','1','1','1','2026-01-01T00:00:00.000000Z');
 INSERT INTO channel_capabilities(id,channel_id,enabled,operation,auto_disable_allowed,available_models,test_model,test_pricing_model_id) VALUES('@id','@id',TRUE,'responses',TRUE,` + models + `,'wire','@id');
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'x',created_at,channel_id,id FROM channel_capabilities;
 INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy','{"automatic_disable":{"enabled":true,"error_status_codes":[401],"error_message_keywords":["configured"]},"scheduled_testing":{"mode":"failure_only","interval_minutes":1,"auto_recover":true,"prompt":"hi"}}')`
	_, err := db.Exec(strings.NewReplacer("@id", id, "@base", mock.URL).Replace(seed))
	must(t, err)
	ctx := t.Context()
	rt := new(routing.Runtime)
	must(t, rt.Reload(ctx, db, sqlite))
	j, err := journal.Open(filepath.Join(t.TempDir(), "log"))
	must(t, err)
	defer j.Close()
	w := New(db, sqlite, rt, nil, j)
	cfg, err := settings(db.QueryRow(policySQL))
	must(t, err)
	w.round(ctx, cfg.Test)
	if requests.Load() != 0 {
		t.Fatal("healthy probe")
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.Run(run) }()
	defer func() { cancel(); <-done }()
	body := []byte("SECRET CONFIGURED")
	w.Report(id, 500, body)
	clear(body)
	disabled := func() bool {
		var value bool
		must(t, db.QueryRow(`SELECT auto_disabled FROM channel_capabilities WHERE id=$1`, id).Scan(&value))
		return value
	}
	until := time.Now().Add(3 * time.Second)
	for !disabled() {
		if time.Now().After(until) {
			t.Fatal("not disabled")
		}
		time.Sleep(5 * time.Millisecond)
	}
	must(t, w.identity(ctx))
	must(t, w.probe(ctx, id, cfg.Test))
	if disabled() || requests.Load() != 1 {
		t.Fatal("not recovered")
	}
	calls := 0
	must(t, j.Replay(func(key string, b []byte) error {
		var e ledger.Event
		if err := json.Unmarshal(b, &e); err != nil {
			return err
		}
		if e.Source != "scheduled_test" || e.Outcome != "succeeded" || e.Usage == nil || e.Usage.OutputTokens != 3 {
			return fmt.Errorf("invalid event: %s", e.ErrorCode)
		}
		calls++
		return ledger.Persist(ctx, db, sqlite, e)
	}))
	if calls != 1 {
		t.Fatal(calls)
	}
	var count int
	must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE object_type='channel_capability' AND reason NOT LIKE '%SECRET%'`).Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
	must(t, w.transition(ctx, report{id: id, status: 401}, ""))
	if !disabled() {
		t.Fatal("status did not disable")
	}
	exerciseTransport(t, w, cfg.Test, mock.URL, &requests)
	_, err = db.Exec(`UPDATE upstream_accesses SET base_url='http://example.invalid' WHERE id=$1`, id)
	if sqlite && err != nil {
		_, err = db.Exec(`UPDATE upstream_accesses SET base_url='http://example.invalid',updated_at=ag_now() WHERE id=$1`, id)
	}
	must(t, err)
	if _, err = w.prepare(ctx, id, cfg.Test); err == nil {
		t.Fatal("unsafe plain HTTP")
	}
}
