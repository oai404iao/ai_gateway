package probe

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/oai404iao/ai_gateway/internal/testutil"

	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/quota"
)

func TestProbePostgres(t *testing.T) {
	exercise(t, testutil.Postgres(t), false)
}

func exerciseTransport(t *testing.T, w *Worker, cfg schedule, base string, direct *atomic.Int32) {
	ctx := t.Context()
	var general, chat, codex, subscription atomic.Int32
	probeSessions := make(chan string, 2)
	var response atomic.Value
	response.Store(func(rw http.ResponseWriter) {
		general.Add(1)
		io.WriteString(rw, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	})
	via := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.Header.Get("Proxy-Authorization") == "" {
			t.Error("missing proxy request or authentication")
		}
		switch r.URL.Path {
		case "/v1/responses":
			response.Load().(func(http.ResponseWriter))(rw)
		case "/v1/chat/completions":
			chat.Add(1)
			var in struct{ N int }
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.N != 2 {
				t.Errorf("expected transformed chat probe n=2, got %d", in.N)
			}
			response.Load().(func(http.ResponseWriter))(rw)
		case "/subscription/v1/responses":
			if r.Header.Get("X-Workspace-ID") != "abc" || r.Header.Get("Authorization") != "Bearer SECRET-ACCESS" {
				t.Error("invalid subscription probe")
			}
			if subscription.Add(1) > 1 {
				rw.WriteHeader(429)
				io.WriteString(rw, `{"error":{"code":"insufficient_quota"}}`)
				return
			}
			io.WriteString(rw, `{"model":"subscription","usage":{"input_tokens":2,"output_tokens":3}}`)
		case "/api/responses":
			codex.Add(1)
			var in map[string]any
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["stream"] != true || in["store"] != false || in["model"] != "wire" || r.Header.Get("Authorization") != "Bearer SECRET-ACCESS" {
				t.Error("invalid Codex probe")
			}
			session := r.Header.Get("Session-Id")
			if uuid.Validate(session) != nil || in["prompt_cache_key"] != session {
				t.Error("probe cache and session disagree")
			}
			probeSessions <- session
			rw.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(rw, "data: "+`{"type":"response.completed","response":{"id":"probe","model":"observed","usage":{"input_tokens":7,"output_tokens":4}}}`+"\n\n")
		default:
			t.Error("unexpected target")
			rw.WriteHeader(404)
		}
	}))
	defer via.Close()
	now, bypass, models, empty := "now()", `ARRAY['127.0.0.1']::text[]`, `ARRAY['wire']::text[]`, `ARRAY[]::text[]`
	if w.sqlite {
		now, bypass, models, empty = "ag_now()", `'["127.0.0.1"]'`, `'["wire"]'`, `'[]'`
	}
	exec := func(t *testing.T, s string) {
		t.Helper()
		_, err := w.db.ExecContext(ctx, strings.NewReplacer("@id", id, "@via", via.URL, "@base", base, "@now", now, "@models", models).Replace(s))
		must(t, err)
	}
	exec(t, `INSERT INTO proxies(id,name,proxy_url,username,password) VALUES('@id','proxy','@via','username','SECRET-PROXY');
 INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls,provider_kind,proxy_id) VALUES('@id','probe','header','x-probe-cred','probe-secret','["@base"]','general','@id');
 UPDATE upstream_channels SET credential_id='@id',updated_at=@now WHERE id='@id'`)
	cfg.Mode = "global"
	setProbePolicy(t, w.db, w.sqlite, "global", []int{429, 503})
	must(t, w.rt.Publish(ctx, w.db, w.sqlite))
	checkProbe := func(t *testing.T, model, cost, credential string) {
		t.Helper()
		e := latestProbe(t, w)
		if e.Source != "scheduled_test" || e.ResponseModel != model || e.Outcome != "succeeded" || e.BillableAmount != cost || e.UpstreamCredentialID != credential {
			t.Fatalf("invalid probe: %+v", e)
		}
	}
	must(t, w.probe(ctx, ctx, id, cfg))
	checkProbe(t, "wire", "0.000005", id)
	if general.Load() != 1 || direct.Load() != 1 {
		t.Fatal("probe bypassed configured proxy")
	}
	exec(t, `UPDATE proxies SET no_proxy_hosts=`+bypass+`,updated_at=@now WHERE id='@id'`)
	must(t, w.probe(ctx, ctx, id, cfg))
	checkProbe(t, "wire", "0.000005", id)
	if general.Load() != 1 || direct.Load() != 2 {
		t.Fatal("explicit host bypass not applied")
	}
	exec(t, `UPDATE proxies SET enabled=false,updated_at=@now WHERE id='@id'`)
	if w.probe(ctx, ctx, id, cfg) == nil || direct.Load() != 2 || general.Load() != 1 {
		t.Fatal("disabled proxy was used or bypassed")
	}
	exec(t, `UPDATE proxies SET enabled=true,no_proxy_hosts=`+empty+`,updated_at=@now WHERE id='@id'`)
	disable := func(t *testing.T) {
		t.Helper()
		w.Report(testBinding(t, w, id), 503, "")
		must(t, w.transition(ctx, <-w.queue, nil))
	}
	lateProbe := func(t *testing.T, change func()) {
		t.Helper()
		entered, release := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		defer resume()
		response.Store(func(rw http.ResponseWriter) {
			close(entered)
			<-release
			io.WriteString(rw, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
		})
		done := make(chan error, 1)
		go func() { done <- w.probe(ctx, ctx, id, cfg) }()
		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("probe exited before barrier: %v", err)
		}
		change()
		newer := testBinding(t, w, id)
		if !newer.Disabled {
			t.Fatal("expected disabled capability")
		}
		resume()
		must(t, <-done)
		checkProbe(t, "wire", "0.000005", id)
		after := testBinding(t, w, id)
		if !after.Disabled || after.Version != newer.Version {
			t.Fatal("old successful probe restored stale target")
		}
	}
	disable(t)
	t.Run("late_probe", func(t *testing.T) {
		lateProbe(t, func() {
			exec(t, `UPDATE channel_capabilities SET auto_disabled=FALSE,auto_disable_reason=NULL,auto_disable_at=NULL,revision='`+uuid.NewString()+`',updated_at=@now WHERE id='@id'`)
			disable(t)
		})
	})
	t.Run("metadata_policy_changed", func(t *testing.T) {
		lateProbe(t, func() {
			exec(t, `UPDATE upstream_channels SET filter_client_metadata=TRUE,updated_at=@now WHERE id='@id'`)
		})
		exec(t, `UPDATE upstream_channels SET filter_client_metadata=FALSE,updated_at=@now WHERE id='@id'`)
	})
	t.Run("tier_revoked", func(t *testing.T) {
		lateProbe(t, func() {
			exec(t, `UPDATE models SET advanced_billing='{"service_tiers":[{"id":"priority","multiplier":"2"},{"id":"default","multiplier":"1","enabled":false}]}',updated_at=@now WHERE id='@id'`)
		})
		exec(t, `UPDATE models SET advanced_billing='{}',updated_at=@now WHERE id='@id'`)
	})
	exerciseMetering(t, w, cfg, &response)
	t.Run("chat_choices", func(t *testing.T) {
		const chatID = "00000000-0000-4000-8000-000000000126"
		exec(t, strings.ReplaceAll(`INSERT INTO channel_capabilities(id,channel_id,operation,enabled,auto_disable_allowed,available_models,test_model,test_pricing_model_id,override_document)
 VALUES('@chat','@id','chat_completion',TRUE,TRUE,@models,'wire','@id','{"version":1,"api_format":"open_ai_chat_completions","request_json":[{"op":"add","path":"/n","value":2}]}');
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'chat',created_at,channel_id,id FROM channel_capabilities WHERE id='@chat'`, "@chat", chatID))
		w.Report(testBinding(t, w, chatID), 503, "")
		must(t, w.transition(ctx, <-w.queue, nil))
		for _, tc := range []struct {
			second, outcome, state, calculated, charged string
			disabled                                    bool
		}{
			{"", "failed", "partial", "", "0", true},
			{`,{"index":1,"finish_reason":"stop"}`, "succeeded", "final", "0.000005", "0.000005", false},
		} {
			response.Store(func(rw http.ResponseWriter) {
				io.WriteString(rw, `{"choices":[{"index":0,"finish_reason":"stop"}`+tc.second+`],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
			})
			must(t, w.probe(ctx, ctx, chatID, cfg))
			e := latestProbe(t, w)
			if e.Outcome != tc.outcome || e.UsageState != tc.state || e.CalculatedAmount != tc.calculated || e.BillableAmount != tc.charged {
				t.Errorf("chat probe: %s %s calculated=%q cost=%q", e.Outcome, e.UsageState, e.CalculatedAmount, e.BillableAmount)
			}
			var disabled bool
			must(t, w.db.QueryRow(`SELECT auto_disabled FROM channel_capabilities WHERE id=$1`, chatID).Scan(&disabled))
			if calls := chat.Swap(0); calls != 1 || disabled != tc.disabled {
				t.Errorf("chat calls=%d disabled=%t, want 1, %t", calls, disabled, tc.disabled)
			}
		}
	})
	t.Run("oversized_error", func(t *testing.T) {
		response.Store(func(rw http.ResponseWriter) {
			rw.Header().Set("Content-Type", "text/event-stream")
			rw.WriteHeader(400)
			io.WriteString(rw, `data: {"type":"error","error":{"code":"configured"}}`+"\n\n"+strings.Repeat(" ", 1<<20))
		})
		must(t, w.probe(ctx, ctx, id, cfg))
		if n, _ := w.QueueLoad(); n != 0 {
			t.Fatal("partial error triggered keyword disable")
		}
	})
	response.Store(func(rw http.ResponseWriter) {
		rw.Header().Set("Retry-After", "120")
		rw.WriteHeader(429)
		io.WriteString(rw, `{"error":{"code":"provider_limit","message":"Rate limit exceeded.","extra":"probe-detail"}}`)
	})
	must(t, w.probe(ctx, ctx, id, cfg))
	if e := latestProbe(t, w); e.ErrorCode != "provider_limit" {
		t.Fatal(e)
	}
	var summary string
	must(t, w.db.QueryRowContext(ctx, `SELECT error_summary FROM request_logs WHERE error_code='provider_limit'`).Scan(&summary))
	if !strings.HasPrefix(summary, "Rate limit exceeded.\n\n{") || !strings.Contains(summary, "probe-detail") {
		t.Fatalf("unexpected probe summary: %q", summary)
	}
	if n, _ := w.QueueLoad(); n != 0 {
		t.Fatalf("429 or echoed input queued %d disables", n)
	}
	if !errors.Is(w.probe(ctx, ctx, id, cfg), provider.ErrUnavailable) {
		t.Fatal("scheduled probe ignored rate cooldown")
	}
	exec(t, `UPDATE upstream_credentials SET proxy_id=NULL,updated_at=@now WHERE id='@id'`)
	seed := func(id string) {
		tx, err := w.db.Begin()
		must(t, err)
		defer tx.Rollback()
		var rev string
		must(t, tx.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, id).Scan(&rev))
		now := time.Now()
		must(t, quota.Apply(ctx, tx, w.sqlite, id, rev, provider.QuotaSnapshot{ObservedAt: now,
			Balances: []provider.Balance{{ID: "cash", Kind: "workspace", Unit: provider.Unit{Kind: "currency", Currency: "USD"}, Remaining: new("2")}},
			Funding:  []provider.FundingSource{{ID: "plan", Kind: "subscription", Availability: "available"}, {ID: "paid", Kind: "extra_credits", Availability: "available", BalanceIDs: []string{"cash"}}},
		}, now.Add(time.Hour)))
		must(t, tx.Commit())
	}
	const cid = "00000000-0000-4000-8000-000000000124"
	exec(t, strings.ReplaceAll(`INSERT INTO proxies(id,name,proxy_url,username,password) VALUES('@cid','codex-proxy','@via','username','SECRET-PROXY');
 INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind,proxy_id) VALUES('@cid','codex','oauth','["@base/api"]','codex','@cid');
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,available_models) VALUES('codex','{"account_id":"mock-account"}','@cid','codex','mock-account','SECRET-ID','SECRET-ACCESS','SECRET-REFRESH',@now,'["wire"]');
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES('@cid','codex','codex','@base/api');
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES('@cid','@id','@cid','@cid','codex');
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models,test_model,test_pricing_model_id,billing_multiplier) VALUES('@cid','@cid','responses',TRUE,@models,'wire','@id','2');
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'codex',created_at,channel_id,id FROM channel_capabilities WHERE id='@cid'`, "@cid", cid))
	t.Run("codex", func(t *testing.T) {
		if !errors.Is(w.probe(ctx, ctx, cid, cfg), provider.ErrUnavailable) || codex.Load() != 0 {
			t.Fatal("strict probe dispatched")
		}
		seed(cid)
		must(t, w.probe(ctx, ctx, cid, cfg))
		checkProbe(t, "observed", "0.000022", cid)
		first := <-probeSessions
		must(t, w.probe(ctx, ctx, cid, cfg))
		checkProbe(t, "observed", "0.000022", cid)
		second := <-probeSessions
		t.Logf("Codex probe sessions: %s %s", first, second)
		if first == second {
			t.Fatal("independent probes shared an identity")
		}
		var cost string
		must(t, w.db.QueryRowContext(ctx, `SELECT CAST(s.cost_amount AS TEXT) FROM request_settlements s JOIN request_metering_facts f ON f.id=s.request_id WHERE f.upstream_credential_id=$1 AND f.request_source='scheduled_test' AND f.user_id=$2`, cid, userID).Scan(&cost))
		if strings.TrimRight(cost, "0") != "0.000022" {
			t.Fatalf("settled %s", cost)
		}
		exec(t, `UPDATE upstream_credentials SET allowed_base_urls='["@base/other"]',updated_at=@now`)
		if w.probe(ctx, ctx, cid, cfg) == nil {
			t.Fatal("wrong target scope")
		}
		exec(t, `UPDATE upstream_credentials SET allowed_base_urls='["@base/api"]',updated_at=@now;
 UPDATE oauth_credentials SET access_token_expires_at='2020-01-01T00:00:00.000000Z',updated_at=@now`)
		if w.probe(ctx, ctx, cid, cfg) == nil {
			t.Fatal("expired credential")
		}
		exec(t, `UPDATE oauth_credentials SET access_token_expires_at=NULL,reauth_required=true,updated_at=@now`)
		if w.probe(ctx, ctx, cid, cfg) == nil || direct.Load() != 2 || codex.Load() != 2 {
			t.Fatal("invalidated Codex credential used")
		}
	})
	t.Run("subscription", func(t *testing.T) {
		const sid = "00000000-0000-4000-8000-000000000125"
		exec(t, strings.NewReplacer("@sid", sid, "@provider", providertest.Kind, "@cid", cid).Replace(`
 INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,provider_kind,proxy_id) VALUES('@sid','subscription','oauth','["@base/subscription"]','@provider','@cid');
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,access_token,refresh_token,last_refreshed_at,available_models) VALUES('@provider','{"workspace_id":"abc"}','@sid','subscription','abc','SECRET-ACCESS','SECRET-REFRESH',@now,'["wire"]');
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES('@sid','subscription','@provider','@base/subscription');
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES('@sid','@id','@sid','@sid','subscription');
 INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models,test_model,test_pricing_model_id) VALUES('@sid','@sid','responses',TRUE,@models,'wire','@id');
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'subscription',created_at,channel_id,id FROM channel_capabilities WHERE id='@sid'`))
		if _, err := w.prepare(ctx, sid, cfg); err != unsafeTarget {
			t.Fatalf("unregistered provider: %v", err)
		}
		seed(sid)
		ctx := provider.WithRegistry(ctx, providertest.Registry(base))
		must(t, w.probe(ctx, ctx, sid, cfg))
		checkProbe(t, "subscription", "0.000005", sid)
		exec(t, `UPDATE upstream_channels SET allow_extra_credits=true,updated_at=@now WHERE id='`+sid+`'`)
		for _, funding := range []string{"subscription", "extra_credits"} {
			must(t, w.probe(ctx, ctx, sid, cfg))
			e := latestProbe(t, w)
			if e.ErrorCode != "insufficient_quota" || e.ExpectedFundingSource != funding || e.ActualFundingSource != "" {
				t.Fatal(e)
			}
		}
		if err := w.probe(ctx, ctx, sid, cfg); !errors.Is(err, provider.ErrUnavailable) || subscription.Load() != 3 {
			t.Fatalf("probe after credits rejection: %v, calls=%d", err, subscription.Load())
		}
	})
}

func exerciseMetering(t *testing.T, w *Worker, cfg schedule, response *atomic.Value) {
	ctx := t.Context()
	jsonReply := func(status int, body string) func(http.ResponseWriter) {
		return func(rw http.ResponseWriter) {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(status)
			io.WriteString(rw, body)
		}
	}
	for _, tc := range []struct {
		name                                                    string
		reply                                                   func(http.ResponseWriter)
		outcome, upstream, delivery, state, calculated, charged string
		status                                                  int
	}{
		{"final", jsonReply(200, `{"usage":{"input_tokens":2,"output_tokens":3}}`), "succeeded", "completed", "delivered", "final", "0.000005", "0.000005", 200},
		{"failed", jsonReply(400, `{"error":{"message":"invalid input: configured","input":"configured"},"usage":{"input_tokens":2,"output_tokens":3}}`), "failed", "failed", "delivered", "final", "0.000005", "0", 400},
		{"missing", jsonReply(200, `{"status":"completed"}`), "succeeded", "completed", "delivered", "missing", "", "", 200},
		{"invalid", jsonReply(200, `{"usage":[]}`), "succeeded", "completed", "delivered", "invalid", "", "", 200},
		{"partial", func(rw http.ResponseWriter) {
			rw.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(rw, "data: "+`{"usage":{"input_tokens":2,"output_tokens":3}}`+"\n\ndata: "+`{"type":"response.completed"}`+"\n\n")
		}, "succeeded", "completed", "delivered", "partial", "", "", 200},
		{"uncertain", func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, "failed", "unknown", "not_committed", "missing", "", "0", 0},
		{"truncated", func(rw http.ResponseWriter) {
			rw.Header().Set("Content-Length", "100")
			io.WriteString(rw, `{"usage":`)
		}, "failed", "incomplete", "not_committed", "missing", "", "0", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			response.Store(func(rw http.ResponseWriter) {
				calls.Add(1)
				tc.reply(rw)
			})
			if err := w.probe(ctx, ctx, id, cfg); (err != nil) != (tc.delivery == "not_committed") || calls.Load() != 1 {
				t.Fatalf("probe: %v, calls=%d", err, calls.Load())
			}

			e := latestProbe(t, w)
			request := e.ID
			if request == "" || e.Outcome != tc.outcome || e.UpstreamOutcome != tc.upstream ||
				e.DeliveryOutcome != tc.delivery || e.UpstreamStatusCode != tc.status || e.UsageState != tc.state ||
				e.CalculatedAmount != tc.calculated || e.BillableAmount != tc.charged {
				t.Errorf("probe: %s %s %s %d %s calculated=%q cost=%q", e.Outcome, e.UpstreamOutcome, e.DeliveryOutcome, e.UpstreamStatusCode, e.UsageState, e.CalculatedAmount, e.BillableAmount)
			}
			hasUsage := tc.state == "partial" || tc.state == "final"
			var ok bool
			must(t, w.db.QueryRowContext(ctx, `SELECT f.request_source='scheduled_test' AND f.user_id=$1 AND f.api_key_id=$2
 AND f.usage_state=$3 AND f.usage_state=l.usage_state AND f.upstream_outcome=l.upstream_outcome AND f.delivery_outcome=l.delivery_outcome
 AND coalesce(f.upstream_status_code,0)=$4 AND l.upstream_status_code IS NOT DISTINCT FROM f.upstream_status_code
 AND f.calculated_amount IS NOT DISTINCT FROM $5 AND f.cost_amount IS NOT DISTINCT FROM $6
 AND l.calculated_amount IS NOT DISTINCT FROM f.calculated_amount AND l.cost_amount IS NOT DISTINCT FROM f.cost_amount
 AND s.cost_amount IS NOT DISTINCT FROM f.cost_amount
 AND f.input_tokens IS NOT DISTINCT FROM $7 AND f.output_tokens IS NOT DISTINCT FROM $8
 AND l.input_tokens IS NOT DISTINCT FROM f.input_tokens AND l.output_tokens IS NOT DISTINCT FROM f.output_tokens
 FROM request_metering_facts f JOIN request_logs l USING(id) LEFT JOIN request_settlements s ON s.request_id=f.id WHERE f.id=$9`,
				userID, keyID, tc.state, tc.status, sql.NullString{String: tc.calculated, Valid: tc.calculated != ""},
				sql.NullString{String: tc.charged, Valid: tc.charged != ""}, sql.NullInt64{Int64: 2, Valid: hasUsage},
				sql.NullInt64{Int64: 3, Valid: hasUsage}, request).Scan(&ok))
			if !ok {
				t.Fatal("unexpected probe facts, log or settlement")
			}
		})
	}
}
