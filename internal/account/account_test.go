package account_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/account"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/rankings"
	"github.com/oai404iao/ai_gateway/internal/report"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

const owner = "10000000-0000-4000-8000-000000000001"
const other = "10000000-0000-4000-8000-000000000002"
const first = "20000000-0000-4000-8000-000000000001"
const second = "20000000-0000-4000-8000-000000000002"
const hidden = "20000000-0000-4000-8000-000000000003"
const restricted = "20000000-0000-4000-8000-000000000004"
const stamp = "2025-02-03T15:06:01.000000Z"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type client struct {
	db    *sql.DB
	mux   *http.ServeMux
	token string
}

func setup(t *testing.T, role string) client {
	t.Helper()
	db := testutil.SQLite(t)
	const password = "test login credentials"
	hash, err := auth.HashPassword(password)
	check(t, err)
	_, err = db.Exec(`INSERT INTO users(id,display_name,role,email,password_hash) VALUES($1,'Owner',$2,'owner@example.test',$3),($4,'Other','user',NULL,NULL)`, owner, role, hash, other)
	check(t, err)
	svc := testutil.Auth(t, db, true, testutil.AuthConfig(t))
	mux := http.NewServeMux()
	account.Register(mux, db, true, svc)
	report.Register(mux, db, true, svc)
	w := httptest.NewRecorder()
	svc.Login(w, httptest.NewRequest("POST", "/console/v1/auth/login", nil), "owner@example.test", password)
	var session struct {
		Token string `json:"access_token"`
	}
	check(t, json.Unmarshal(w.Body.Bytes(), &session))
	if session.Token == "" {
		t.Fatal("login rejected", w.Code)
	}
	return client{db, mux, session.Token}
}

func (c client) get(t *testing.T, path string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/console/v1/"+path, nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	w := httptest.NewRecorder()
	c.mux.ServeHTTP(w, req)
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: status %d want %d", path, w.Code, status)
	}
	return w
}
func (c client) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	_, err := c.db.Exec(q, args...)
	check(t, err)
}

func TestOwnKeys(t *testing.T) {
	t.Parallel()
	c := setup(t, "admin")
	for _, id := range []string{first, second, hidden, restricted} {
		uid := owner
		if id == hidden {
			uid = other
		}
		c.exec(t, `INSERT INTO api_keys(id,user_id,name,secret_value,status,allowed_group_ids,allowed_channel_ids,quota_used_amount,created_at,updated_at,is_system) VALUES($1,$2,'A%B'||$1,$3,'active','[]','[]','1.23',$4,$4,$5)`, id, uid, "secret-"+id, stamp, id == restricted)
	}
	page := c.get(t, "me/api-keys?limit=1&q=%25", 200)
	var result struct {
		Total int
		Next  string `json:"next_cursor"`
		Items []struct {
			ID     string
			Amount string `json:"quota_used_amount"`
		}
	}
	check(t, json.Unmarshal(page.Body.Bytes(), &result))
	if result.Total != 2 || len(result.Items) != 1 || result.Items[0].ID != second || result.Items[0].Amount != "1.23000000" || strings.Contains(page.Body.String(), `"permissions":`) || result.Next == "" {
		t.Fatal("wrong scoped first page")
	}
	next := c.get(t, "me/api-keys?q=%25&cursor="+result.Next, 200)
	if !strings.Contains(next.Body.String(), "secret-"+first) || strings.Contains(next.Body.String(), second) {
		t.Fatal("wrong second page")
	}
	c.get(t, "me/api-keys?cursor="+result.Next, 422)
	c.get(t, "me/api-keys?user_id="+other, 422)
	c.get(t, "me/api-keys/"+hidden, 404)
	c.get(t, "me/api-keys/"+restricted, 404)
	if c.get(t, "me/api-keys/"+first, 200).Header().Get("ETag") != `"`+stamp+`"` {
		t.Fatal("missing etag")
	}
}

func logClient(t *testing.T) client {
	t.Helper()
	c := setup(t, "admin")
	c.exec(t, `INSERT INTO api_keys(id,user_id,name,secret_value,status) SELECT id,id,'Test','key-'||id,'active' FROM users WHERE id IN ($1,$2)`, owner, other)
	c.exec(t, `INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
 VALUES(ag_md5_uuid('model'),'m','Model',1,'0.5','0','0','0',ag_now())`)
	return c
}

func (c client) fact(t *testing.T, id, user, source, when string) {
	t.Helper()
	c.exec(t, `INSERT INTO request_metering_facts(id,user_id,api_key_id,request_source,started_at,completed_at,api_format,api_operation,request_protocol,client_model,outcome,peak_pricing,cost_amount,model_id,currency,price_unit_tokens,price_effective_at,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,input_tokens,output_tokens)
 VALUES($1,$2,$2,$3,$4,$4,'open_ai_responses','responses','non_stream','m','succeeded',1,'0.5',ag_md5_uuid('model'),'USD',1,$4,'0.5','0','0','0',1,0)`, id, user, source, when)
}

func TestSelfLogs(t *testing.T) {
	t.Parallel()
	c := logClient(t)
	channel, group := uuid.NewString(), uuid.NewString()
	c.exec(t, `INSERT INTO channel_identity_registry(id,label) VALUES($1,'private-channel')`, channel)
	c.exec(t, `INSERT INTO group_identity_registry(id,label) VALUES($1,'private-group')`, group)
	for id, uid := range map[string]string{first: owner, second: other} {
		c.exec(t, `INSERT INTO request_logs(id,user_id,api_key_id,channel_id,channel_group_id,started_at,completed_at,api_format,client_model,cost_amount,peak_pricing,api_operation,target_operation,dispatch,outcome) VALUES($1,$2,$2,$3,$4,$5,$5,'open_ai_responses','m','0.5',1,'responses','chat_completion','http_full','succeeded')`, id, uid, channel, group, stamp)
	}
	for _, path := range []string{"request-logs", "request-logs/" + first} {
		s := c.get(t, path, 200).Body.String()
		for _, field := range []string{`"channel_id":"` + channel + `"`, `"channel_group_id":"` + group + `"`, `"channel_name":"private-channel"`, `"channel_group_name":"private-group"`} {
			if !strings.Contains(s, field) {
				t.Fatalf("%s missing %s", path, field)
			}
		}
	}
	for _, path := range []string{"me/request-logs?billed=false", "me/request-logs/" + first} {
		s := c.get(t, path, 200).Body.String()
		for _, forbidden := range []string{`"channel_`, channel, group, "private-channel", "private-group", other} {
			if strings.Contains(s, forbidden) {
				t.Fatalf("%s exposed %s", path, forbidden)
			}
		}
		for _, field := range []string{`"target_operation":"chat_completion"`, `"dispatch":"http_full"`, `"charged_amount":null`, `"cost_amount":"0.50000000"`, `"client_kind":null`, `"session_source":null`, `"session_id":null`} {
			if !strings.Contains(s, field) {
				t.Fatalf("%s missing %s", path, field)
			}
		}
	}
	c.fact(t, first, owner, "client", stamp)
	c.exec(t, `INSERT INTO request_settlements(request_id,settled_at,cost_amount,currency) VALUES($1,$2,'0.5','USD')`, first, stamp)
	for _, path := range []string{"me/request-logs?model=m&billed=true&outcome=succeeded", "me/request-logs/" + first} {
		s := c.get(t, path, 200).Body.String()
		if !strings.Contains(s, `"cost_amount":"0.50000000"`) || !strings.Contains(s, `"charged_amount":"0.50000000"`) || !strings.Contains(s, `"peak_pricing":true`) {
			t.Fatal("log scope or fields incorrect")
		}
	}
	c.get(t, "me/request-logs?user_id="+other, 422)
	c.get(t, "me/request-logs/"+second, 404)
	c.get(t, "me/request-logs?api_operation=invalid", 422)
}

func TestBridgeLogFilters(t *testing.T) {
	c := logClient(t)
	for id, uid := range map[string]string{first: owner, second: other} {
		c.exec(t, `INSERT INTO request_logs(id,user_id,api_key_id,started_at,completed_at,api_format,client_model,api_operation,dispatch,bridge_reason,bridge_finish_reason,outcome)
 VALUES($1,$2,$2,$3,$3,'open_ai_responses','m','responses','ws_full','cold','proof_budget','succeeded')`, id, uid, stamp)
	}
	for _, base := range []string{"me/request-logs", "request-logs"} {
		for _, path := range []string{base + "?dispatch=ws_full&bridge_reason=cold&bridge_finish_reason=proof_budget", base + "/" + first} {
			body := c.get(t, path, 200).Body.String()
			if !strings.Contains(body, first) || !strings.Contains(body, `"bridge_reason":"cold"`) || !strings.Contains(body, `"bridge_finish_reason":"proof_budget"`) || base == "me/request-logs" && strings.Contains(body, second) {
				t.Fatalf("%s: %s", path, body)
			}
		}
		for _, query := range []string{"dispatch=ws_delta", "bridge_reason=exact", "bridge_finish_reason=cold"} {
			if body := c.get(t, base+"?"+query, 200).Body.String(); !strings.Contains(body, `"items":[]`) {
				t.Fatalf("%s?%s: %s", base, query, body)
			}
		}
		for _, query := range []string{"dispatch=other", "bridge_reason=", "bridge_reason=%25", "bridge_finish_reason=" + strings.Repeat("a", 65)} {
			c.get(t, base+"?"+query, 422)
		}
	}
}

func TestFinancialStatsWithoutRequestLogs(t *testing.T) {
	t.Parallel()
	c := logClient(t)
	c.exec(t, `DROP TABLE request_logs`)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	when := day.Format("2006-01-02T15:04:05.000000Z")
	for id, user := range map[string]string{first: owner, second: other} {
		c.fact(t, id, user, "client", when)
		c.exec(t, `INSERT INTO request_settlements(request_id,settled_at,cost_amount,currency) VALUES($1,$2,'0.5','USD')`, id, when)
	}
	var usage struct {
		Count int `json:"total_request_count"`
	}
	check(t, json.Unmarshal(c.get(t, "me/usage", 200).Body.Bytes(), &usage))
	if usage.Count != 1 {
		t.Fatalf("personal usage: %+v", usage)
	}
	for path, want := range map[string]string{"statistics/costs": "0.50000000", "system/statistics/costs": "1.00000000"} {
		var costs struct {
			Summary struct {
				Amount string `json:"cost_amount"`
			}
		}
		check(t, json.Unmarshal(c.get(t, path, 200).Body.Bytes(), &costs))
		if costs.Summary.Amount != want {
			t.Fatalf("%s: got %s, want %s", path, costs.Summary.Amount, want)
		}
	}
	check(t, rankings.Refresh(t.Context(), c.db, true, day.Add(time.Hour)))
	var board struct {
		Total   string `json:"total_cost_amount"`
		Entries []struct {
			Amount string `json:"cost_amount"`
		}
	}
	path := "statistics/spend-leaderboard?period_start=" + day.Format(time.DateOnly)
	check(t, json.Unmarshal(c.get(t, path, 200).Body.Bytes(), &board))
	if board.Total != "1" || len(board.Entries) != 2 || board.Entries[0].Amount != "0.5" || board.Entries[1].Amount != "0.5" {
		t.Fatalf("leaderboard: %+v", board)
	}
}

func TestCalendar(t *testing.T) {
	t.Parallel()
	c := logClient(t)
	now := time.Now().UTC()
	for _, day := range []int{-365, -4, -1, 0} {
		when := now.AddDate(0, 0, day).Format("2006-01-02T15:04:05.000000Z")
		c.fact(t, uuid.NewString(), owner, "client", when)
		c.fact(t, uuid.NewString(), other, "client", when)
		c.fact(t, uuid.NewString(), owner, "scheduled_test", when)
	}
	var report struct {
		Days   []any
		Total  int `json:"total_request_count"`
		Streak int `json:"current_streak_days"`
	}
	check(t, json.Unmarshal(c.get(t, "me/usage", 200).Body.Bytes(), &report))
	if len(report.Days) != 365 || report.Total != 3 || report.Streak != 2 {
		t.Fatal("calendar must use only client facts within UTC year")
	}
}

func TestSessionScope(t *testing.T) {
	t.Parallel()
	c := setup(t, "user")
	if body := c.get(t, "me/sessions", 200).Body.String(); !strings.Contains(body, `"is_current":true`) {
		t.Fatalf("expected current session, got %s", body)
	}
	c.exec(t, `UPDATE user_sessions SET revoked_at=$1`, stamp)
	c.get(t, "me/usage", 401)
}
func TestInvitationScope(t *testing.T) {
	t.Parallel()
	c := setup(t, "user")
	c.get(t, "registration-invitation-codes", 403)
	c.get(t, "registration-invitation-codes/"+first, 403)
	a := setup(t, "admin")
	a.exec(t, `INSERT INTO registration_invitation_codes(id,code_hash,name,enabled,initial_balance_amount,updated_at,user_group_id,created_by) SELECT $1,CAST('forbidden-hash' AS BLOB),'welcome',1,'0',$2,user_group_id,id FROM users WHERE id=$3`, first, stamp, owner)
	for _, path := range []string{"registration-invitation-codes", "registration-invitation-codes/" + first} {
		s := a.get(t, path, 200).Body.String()
		if strings.Contains(s, "forbidden-hash") || !strings.Contains(s, "welcome") {
			t.Fatal("invitation projection incorrect")
		}
	}
}

func TestFlatPriceLogSnapshot(t *testing.T) {
	t.Parallel()
	c := logClient(t)
	c.exec(t, `INSERT INTO request_logs(id,user_id,api_key_id,started_at,completed_at,api_format,client_model,peak_pricing,api_operation,outcome,billing_mode,flat_unit_price,billable_units)
 VALUES($1,$2,$2,$3,$3,'open_ai_images','m',0,'images_generation','succeeded','per_image','0.04','2')`, first, owner, stamp)
	for _, base := range []string{"me/request-logs", "request-logs"} {
		for _, path := range []string{base, base + "/" + first} {
			body := c.get(t, path, 200).Body.String()
			for _, field := range []string{`"billing_mode":"per_image"`, `"flat_unit_price":"0.04"`, `"billable_units":"2"`, `"charged_amount":null`} {
				if !strings.Contains(body, field) {
					t.Fatalf("%s: missing %s in %s", path, field, body)
				}
			}
		}
	}
}

func TestChargeFollowsSettlementRetry(t *testing.T) {
	t.Parallel()
	c := logClient(t)
	ctx := t.Context()
	var model string
	check(t, c.db.QueryRow(`SELECT id FROM models WHERE source_model_id='m'`).Scan(&model))
	now := time.Now().UTC()
	e := ledger.Event{ID: first, UserID: owner, APIKeyID: owner, ModelID: model, ClientModel: "m", Operation: "responses", StartedAt: now, CompletedAt: now, StatusCode: 200,
		Outcome: "succeeded", UpstreamOutcome: "completed", DeliveryOutcome: "delivered", UsageState: "final", Usage: &ledger.Usage{InputTokens: 4, OutputTokens: 1},
		Price: &ledger.Price{Currency: "USD", UnitTokens: 1000, EffectiveAt: now, InputUnitPrice: "1", CachedInputUnitPrice: "0", CacheWriteUnitPrice: "0", OutputUnitPrice: "2"}}
	var p ledger.Pipeline
	check(t, p.Admit(ctx, c.db, true, e))
	check(t, e.Meter())
	c.exec(t, `CREATE TRIGGER fail_debit BEFORE UPDATE ON api_keys BEGIN SELECT RAISE(ABORT,'debit unavailable'); END`)
	if err := p.Finish(ctx, c.db, true, e); err == nil {
		t.Fatal("expected debit failure")
	}
	logs := requestlog.New(c.db, true, &p)
	logs.TryEnqueue(requestlog.NewEntry(e, requestlog.Client{}))
	logs.Drain(ctx)
	verify := func(billed string, ownerCharge, adminCharge any) {
		t.Helper()
		for base, want := range map[string]any{"me/request-logs": ownerCharge, "request-logs": adminCharge} {
			var page struct {
				Items []map[string]any `json:"items"`
			}
			check(t, json.Unmarshal(c.get(t, base+"?billed="+billed, 200).Body.Bytes(), &page))
			if len(page.Items) != 1 {
				t.Fatal(page)
			}
			var detail map[string]any
			check(t, json.Unmarshal(c.get(t, base+"/"+first, 200).Body.Bytes(), &detail))
			for _, row := range []map[string]any{page.Items[0], detail} {
				charge, ok := row["charged_amount"]
				t.Log(base, row["id"], row["cost_amount"], charge, row["billed_at"])
				if !ok || row["id"] != first || charge != want || (row["billed_at"] == nil) != (want == nil) || row["cost_amount"] == nil {
					t.Fatal(row)
				}
			}
		}
	}
	verify("false", nil, nil)
	c.exec(t, `DROP TRIGGER fail_debit`)
	check(t, p.Drain(ctx, c.db, true))
	verify("true", "0.00600000", "0.006")
}
