package probe

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestProbePostgres(t *testing.T) {
	raw := os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES")
	if raw == "" {
		t.Skip("requires a disposable local PostgreSQL admin URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/postgres" || u.RawQuery != "sslmode=disable" {
		t.Fatal("requires loopback PostgreSQL")
	}
	admin, err := sql.Open("pgx", raw)
	must(t, err)
	defer admin.Close()
	name := "probe_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.ExecContext(t.Context(), "CREATE DATABASE "+name)
	must(t, err)
	defer func() { _, err := admin.Exec("DROP DATABASE " + name); must(t, err) }()
	u.Path = "/" + name
	db, err := store.Open(t.Context(), u.String())
	must(t, err)
	defer db.Close()
	exercise(t, db, false)
}

func exerciseTransport(t *testing.T, w *Worker, cfg schedule, base string, direct *atomic.Int32) {
	ctx := t.Context()
	var general, codex atomic.Int32
	var failProbe atomic.Bool
	via := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.Header.Get("Proxy-Authorization") == "" {
			t.Error("missing proxy request or authentication")
		}
		switch r.URL.Path {
		case "/v1/responses":
			if failProbe.Swap(false) {
				rw.WriteHeader(429)
				io.WriteString(rw, `{"error":{"code":"provider_limit","message":"Rate limit exceeded.","extra":"probe-detail"}}`)
				return
			}
			general.Add(1)
			io.WriteString(rw, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
		case "/api/responses":
			codex.Add(1)
			var in map[string]any
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["stream"] != true || in["store"] != false || in["model"] != "wire" || r.Header.Get("Authorization") != "Bearer SECRET-ACCESS" {
				t.Error("invalid Codex probe")
			}
			rw.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(rw, "data: "+`{"type":"response.completed","response":{"id":"probe","model":"observed","usage":{"input_tokens":7,"output_tokens":4}}}`+"\n\n")
		default:
			t.Error("unexpected target")
			rw.WriteHeader(404)
		}
	}))
	defer via.Close()
	now, bypass, models := "now()", `ARRAY['127.0.0.1']::text[]`, `ARRAY['wire']::text[]`
	if w.sqlite {
		now, bypass, models = "ag_now()", `'["127.0.0.1"]'`, `'["wire"]'`
	}
	exec := func(t *testing.T, s string) {
		t.Helper()
		_, err := w.db.ExecContext(ctx, strings.NewReplacer("@id", id, "@via", via.URL, "@base", base, "@now", now, "@models", models).Replace(s))
		must(t, err)
	}
	exec(t, `INSERT INTO proxies(id,name,proxy_url,username,password) VALUES('@id','proxy','@via','username','SECRET-PROXY'); UPDATE upstream_accesses SET proxy_id='@id',updated_at=@now WHERE id='@id'`)
	cfg.Mode = "global"
	replay := func(t *testing.T, model, cost, credential string) {
		t.Helper()
		var n int
		must(t, w.j.Replay(func(key string, b []byte) error {
			n++
			var e ledger.Event
			if bytes.Contains(b, []byte("SECRET")) || json.Unmarshal(b, &e) != nil || e.Source != "scheduled_test" || e.ResponseModel != model || e.Outcome != "succeeded" || e.CostAmount != cost || e.UpstreamCredentialID != credential {
				return fmt.Errorf("invalid probe event: %s %s", e.Outcome, e.ErrorCode)
			}
			return ledger.Persist(ctx, w.db, w.sqlite, e)
		}))
		if n != 1 {
			t.Fatalf("got %d probe events", n)
		}
	}
	must(t, w.probe(ctx, id, cfg))
	replay(t, "wire", "0.00000500", "")
	if general.Load() != 1 || direct.Load() != 1 {
		t.Fatal("probe bypassed configured proxy")
	}
	failProbe.Store(true)
	must(t, w.probe(ctx, id, cfg))
	must(t, w.j.Replay(func(key string, b []byte) error {
		var e ledger.Event
		if bytes.Contains(b, []byte("SECRET")) || json.Unmarshal(b, &e) != nil || e.ErrorCode != "provider_limit" {
			return fmt.Errorf("invalid probe failure record")
		}
		return ledger.Persist(ctx, w.db, w.sqlite, e)
	}))
	var summary string
	must(t, w.db.QueryRowContext(ctx, `SELECT error_summary FROM request_logs WHERE error_code='provider_limit'`).Scan(&summary))
	if !strings.HasPrefix(summary, "Rate limit exceeded.\n\n{") || !strings.Contains(summary, "probe-detail") {
		t.Fatalf("unexpected probe summary: %q", summary)
	}
	exec(t, `UPDATE proxies SET no_proxy_hosts=`+bypass+`,updated_at=@now WHERE id='@id'`)
	must(t, w.probe(ctx, id, cfg))
	replay(t, "wire", "0.00000500", "")
	if general.Load() != 1 || direct.Load() != 2 {
		t.Fatal("explicit host bypass not applied")
	}
	exec(t, `UPDATE proxies SET enabled=false,updated_at=@now WHERE id='@id'`)
	if w.probe(ctx, id, cfg) == nil || direct.Load() != 2 || general.Load() != 1 {
		t.Fatal("disabled proxy was used or bypassed")
	}
	exec(t, `UPDATE upstream_accesses SET proxy_id=NULL,updated_at=@now WHERE id='@id'`)
	const cid = "00000000-0000-4000-8000-000000000124"
	exec(t, strings.ReplaceAll(`INSERT INTO proxies(id,name,proxy_url,username,password) VALUES('@cid','codex-proxy','@via','username','SECRET-PROXY');
 INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,connector_kind) VALUES('@cid','codex','codex_oauth','["@base/api"]','codex');
 INSERT INTO codex_oauth_credentials(channel_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,available_models) VALUES('@cid','codex','mock-account','SECRET-ID','SECRET-ACCESS','SECRET-REFRESH',@now,'["wire"]');
 INSERT INTO upstream_accesses(id,name,connector_kind,base_url,proxy_id) VALUES('@cid','codex','codex','@base/api','@cid');
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES('@cid','@id','@cid','@cid','codex');
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models,test_model,test_pricing_model_id,billing_multiplier) VALUES('@cid','@cid','responses',TRUE,@models,'wire','@id','2');
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'codex',created_at,channel_id,id FROM channel_capabilities WHERE id='@cid'`, "@cid", cid))
	if w.probe(ctx, cid, cfg) == nil || direct.Load() != 2 || codex.Load() != 0 {
		t.Fatal("Codex dispatched without child")
	}
	t.Run("child", func(t *testing.T) {
		bin := os.Getenv("GATEWAY_TEST_CONNECTOR")
		if bin == "" {
			t.Skip("set GATEWAY_TEST_CONNECTOR to test real Codex probe")
		}
		raw, err := os.ReadFile(bin)
		must(t, err)
		client, err := connector.New(ctx, bin, fmt.Sprintf("%x", sha256.Sum256(raw)))
		must(t, err)
		defer client.Close()
		cw := New(w.db, w.sqlite, w.rt, client, w.j)
		must(t, cw.probe(ctx, cid, cfg))
		replay(t, "observed", "0.00002200", cid)
		var cost string
		must(t, w.db.QueryRowContext(ctx, `SELECT CAST(s.cost_amount AS TEXT) FROM request_settlements s JOIN request_metering_facts f ON f.id=s.request_id WHERE f.upstream_credential_id=$1 AND f.request_source='scheduled_test' AND f.user_id=$2`, cid, userID).Scan(&cost))
		if strings.TrimRight(cost, "0") != "0.000022" {
			t.Fatalf("settled %s", cost)
		}
		exec(t, `UPDATE upstream_credentials SET allowed_base_urls='["@base/other"]',updated_at=@now`)
		if cw.probe(ctx, cid, cfg) == nil {
			t.Fatal("wrong target scope")
		}
		exec(t, `UPDATE upstream_credentials SET allowed_base_urls='["@base/api"]',updated_at=@now;
 UPDATE codex_oauth_credentials SET access_token_expires_at='2020-01-01T00:00:00.000000Z',updated_at=@now`)
		if cw.probe(ctx, cid, cfg) == nil {
			t.Fatal("expired credential")
		}
		exec(t, `UPDATE codex_oauth_credentials SET access_token_expires_at=NULL,reauth_required=true,runtime_status='unavailable',updated_at=@now`)
		if cw.probe(ctx, cid, cfg) == nil || direct.Load() != 2 || codex.Load() != 1 {
			t.Fatal("invalidated Codex credential used")
		}
	})
}
