package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func TestRefreshSQLite(t *testing.T) {
	testRefresh(t, testutil.SQLite(t), true)
}

func testRefresh(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	actor, proxy, id := uuid.NewString(), uuid.NewString(), uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, args ...any) {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("expected true: %s (%v)", query, err)
		}
	}

	h := handler{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return auth.Principal{Role: "admin", UserID: actor}, nil }}
	exec(`INSERT INTO users(id,display_name,role) VALUES($1,'Admin','admin')`, actor)
	rules := `{"chatgpt.com"}`
	if sqlite {
		rules = `["chatgpt.com"]`
	}
	exec(`INSERT INTO proxies(id,name,proxy_url,no_proxy_hosts) VALUES($1,'test','http://proxy.test:8080',$2)`, proxy, rules)
	exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls,proxy_id,transport_kind) VALUES($1,'test','oauth','codex','["https://chatgpt.com/backend-api/codex"]',$2,'rust')`, id.String(), proxy)
	exec(`INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,user_id,id_token,access_token,refresh_token,last_refreshed_at) VALUES('codex','{"account_id":"workspace","user_id":"test-user"}',$1,'test','workspace','test-user','old-id','old-access','old-refresh',$2)`, id.String(), h.stamp(time.Now().Add(-10*24*time.Hour)))
	var calls int
	access := jwt(`{"exp":2100000000}`)
	send := func(o transport.Options, r *http.Request) (*http.Response, error) {
		if o.Kind != transport.Rust {
			t.Fatalf("%s ignored credential transport: %s", r.URL.Path, o.Kind)
		}
		if r.URL.Path == "/oauth/token" {
			calls++
			if _, err := h.execute(ctx, id, "refresh", "", "codex", "", 0); !errors.Is(err, errConflict) {
				t.Fatalf("overlapping refresh: %v", err)
			}
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["refresh_token"] != "old-refresh" || o.Proxy.String() != "http://proxy.test:8080" || in["grant_type"] != "refresh_token" {
				t.Fatal("incorrect refresh input")
			}
			check(`SELECT NOT reauth_required AND refresh_state='uncertain' AND last_error_code='refresh_uncertain' FROM oauth_credentials WHERE credential_id=$1`, id.String())
			return response(map[string]string{"access_token": access, "refresh_token": "new-refresh", "id_token": jwt(`{"https://api.openai.com/auth":{"chatgpt_user_id":"test-user","chatgpt_account_id":"workspace","chatgpt_account_is_fedramp":true,"chatgpt_plan_type":"plus"}}`)})
		}
		if o.Proxy != nil || r.Header.Get("Authorization") != "Bearer "+access || r.Header.Get("X-OpenAI-Fedramp") != "true" || r.Header.Get("ChatGPT-Account-ID") != "workspace" {
			t.Fatal("quota input or no-proxy rule")
		}
		switch r.URL.Path {
		case "/backend-api/wham/rate-limit-reset-credits/consume":
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || uuid.Validate(in["redeem_request_id"]) != nil {
				t.Fatal("invalid redemption id")
			}
			check(`SELECT count(*)=1 FROM quota_reset_events WHERE id=$1 AND outcome='redeeming' AND benefit_id='quota_reset'`, in["redeem_request_id"])
			return response(map[string]any{"code": "reset", "windows_reset": 1})
		case "/backend-api/wham/usage":
			return response(map[string]any{"rate_limit": map[string]any{"allowed": true, "limit_reached": false, "primary_window": map[string]any{"used_percent": 96, "limit_window_seconds": 18000, "reset_at": time.Now().Add(time.Hour).Unix()}}, "rate_limit_reset_credits": map[string]int{"available_count": 1}})
		}
		return nil, errors.New("unexpected request")
	}
	h.network.Send = func(o transport.Options, r *http.Request) (*http.Response, error) { return send(o, r) }
	rt := new(routing.Runtime)
	end := rt.BeginChange()
	_, pending := h.execute(routing.WithRuntime(ctx, rt), id, "refresh", "", "codex", "", 0)
	end(routing.Committed)
	if !errors.Is(pending, routing.ErrPending) || calls != 0 {
		t.Fatalf("refresh before publication: %v calls=%d", pending, calls)
	}
	check(`SELECT refresh_state='idle' AND refresh_generation=0 FROM oauth_credentials WHERE credential_id=$1`, id.String())
	if err := h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	check(`SELECT refresh_generation=1 AND NOT reauth_required AND last_error_code IS NULL AND access_token=$1 AND refresh_token='new-refresh' AND plan_type='plus' AND access_token_expires_at IS NOT NULL FROM oauth_credentials WHERE credential_id=$2`, access, id.String())
	if _, err := h.execute(ctx, id, "refresh", "", "codex", "", 0); err != nil || calls != 1 {
		t.Fatal("stale worker replay")
	}
	mux := http.NewServeMux()
	h.actions(mux)
	call := func(path string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		base := "/console/v1/routing/upstream-credentials/"
		if path == "refresh" {
			base += "codex/"
		}
		r := httptest.NewRequest("POST", base+id.String()+"/"+path, strings.NewReader(`{"confirm":true,"benefit_id":"quota_reset"}`))
		r.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "secret") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d, expected %d", w.Code, status)
		}
		return w.Body.String()
	}
	call("quota/refresh", 204)
	check(`SELECT count(*)=1 FROM credential_quota_snapshots WHERE credential_id=$1`, id.String())
	rejectStale := func(change func()) {
		t.Helper()
		stale, err := h.load(ctx, id.String(), "codex")
		if err != nil {
			t.Fatal(err)
		}
		stale.impl, _ = builtin.From(ctx).Lookup(stale.kind)
		refresh, err := h.sender(ctx, stale.impl, stale.networkPolicy, provider.Refresh)
		if err != nil {
			t.Fatal(err)
		}
		reset, err := h.sender(ctx, stale.impl, stale.networkPolicy, provider.Reset)
		if err != nil {
			t.Fatal(err)
		}
		change()
		if err = h.rotate(ctx, stale, refresh); !errors.Is(err, errConflict) {
			t.Fatalf("refresh claimed with stale transport: %v", err)
		}
		if _, err = h.resetQuota(ctx, stale, actor, uuid.NewString(), "quota_reset", reset); !errors.Is(err, errConflict) {
			t.Fatalf("quota reset claimed with stale transport: %v", err)
		}
		check(`SELECT refresh_state='idle' AND refresh_generation=1 FROM oauth_credentials WHERE credential_id=$1`, id.String())
		check(`SELECT count(*)=0 FROM quota_reset_events WHERE credential_id=$1`, id.String())
	}
	rejectStale(func() {
		exec(`UPDATE upstream_credentials SET transport_kind=NULL,updated_at=`+h.now()+` WHERE id=$1`, id.String())
	})
	rejectStale(func() { testutil.SetDefaultTransport(t, db, sqlite, transport.Rust) })
	var reset struct {
		Correlation string `json:"correlation_id"`
		Refreshed   bool   `json:"quota_refreshed"`
	}
	if json.Unmarshal([]byte(call("quota/reset", 200)), &reset) != nil || !reset.Refreshed {
		t.Fatal("reset response")
	}
	check(`SELECT count(*)=1 FROM quota_reset_events WHERE credential_id=$1 AND correlation_id=$2 AND windows_reset=1 AND outcome='reset'`, id.String(), reset.Correlation)
	check(`SELECT count(*)=2 FROM audit_logs WHERE actor_user_id=$1 AND correlation_id=$2 AND action IN ('quota_reset_requested','reset_quota')`, actor, reset.Correlation)
	setTransport := func(kind string) {
		expr := map[bool]string{true: `json_set(value,'$.upstream.default_transport',$1,'$.upstream.connect_timeout_seconds',7,'$.upstream.response_header_timeout_seconds',41)`, false: `jsonb_set(value,'{upstream}',(value->'upstream') || jsonb_build_object('default_transport',$1::text,'connect_timeout_seconds',7,'response_header_timeout_seconds',41))`}[sqlite]
		exec(`UPDATE system_settings SET value=`+expr+`,updated_at=`+h.now()+` WHERE setting_key='forwarding_policy'`, kind)
	}
	setTransport("rust")
	call("quota/refresh", 204)
	send = func(o transport.Options, r *http.Request) (*http.Response, error) {
		var in map[string]string
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["refresh_token"] != "new-refresh" {
			t.Fatal("stale refresh token")
		}
		if o.Kind != transport.Rust || o.Connect != 7*time.Second || o.Head != 41*time.Second {
			t.Fatal("credential did not inherit system transport or timeouts")
		}
		o.Socket = filepath.Join(t.TempDir(), "missing.sock")
		return transport.New(o).RoundTrip(r)
	}
	call("refresh", 502)
	setTransport("go")
	check(`SELECT NOT reauth_required AND refresh_state='idle' AND refresh_generation=1 AND last_error_code='refresh_unavailable' AND refresh_token='new-refresh' FROM oauth_credentials WHERE credential_id=$1`, id.String())
	send = func(o transport.Options, r *http.Request) (*http.Response, error) {
		if o.Kind != transport.Go {
			t.Fatalf("inherited transport did not follow updated default: %s", o.Kind)
		}
		return response(map[string]string{"refresh_token": "rotated"})
	}
	before, err := quota.Get(ctx, db, id.String(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	call("refresh", 204)
	if _, err := quota.Get(ctx, db, id.String(), time.Now()); !errors.Is(err, sql.ErrNoRows) {
		t.Error("rotation promoted a previous quota observation", err)
	}
	check(`SELECT q.credential_revision=$1 AND q.credential_revision<>u.revision FROM upstream_credentials u JOIN credential_quota_snapshots q ON u.id=q.credential_id WHERE u.id=$2`, before.Revision, id.String())
	check(`SELECT refresh_generation=2 AND access_token=$1 AND refresh_token='rotated' AND access_token_expires_at IS NOT NULL FROM oauth_credentials WHERE credential_id=$2`, access, id.String())
	send = func(transport.Options, *http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded }
	call("quota/refresh", 502)
	status, httpCode := http.StatusTooManyRequests, "rate_limit_exceeded"
	send = func(_ transport.Options, r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/backend-api/wham/usage" {
			t.Fatal("unexpected redemption after authentication failure")
		}
		res, err := response(map[string]any{"error": map[string]string{"code": httpCode}})
		res.StatusCode = status
		return res, err
	}
	call("quota/refresh", 502)
	check(`SELECT NOT reauth_required AND refresh_state='idle' FROM oauth_credentials WHERE credential_id=$1`, id.String())
	status, httpCode = http.StatusUnauthorized, "invalid_token"
	trigger := `CREATE FUNCTION deny_reauth() RETURNS trigger AS $$ BEGIN INSERT INTO rejected_write VALUES(1); RETURN NEW; END $$ LANGUAGE plpgsql;
 CREATE TRIGGER reject_reauth AFTER UPDATE OF reauth_required ON oauth_credentials FOR EACH ROW EXECUTE FUNCTION deny_reauth()`
	drop := `DROP TRIGGER reject_reauth ON oauth_credentials`
	if sqlite {
		trigger = `CREATE TRIGGER reject_reauth AFTER UPDATE OF reauth_required ON oauth_credentials BEGIN INSERT INTO rejected_write VALUES(1); END`
		drop = `DROP TRIGGER reject_reauth`
	}
	exec(`CREATE TABLE missing_parent(id INTEGER PRIMARY KEY); CREATE TABLE rejected_write(id INTEGER REFERENCES missing_parent(id) DEFERRABLE INITIALLY DEFERRED); ` + trigger)
	w := httptest.NewRecorder()
	request := routing.WithOutcome(routing.WithRuntime(ctx, new(routing.Runtime)), w.Header())
	mux.ServeHTTP(w, httptest.NewRequestWithContext(request, "POST", "/console/v1/routing/upstream-credentials/"+id.String()+"/quota/refresh", nil))
	if w.Code != 502 || w.Header().Get("X-Configuration-Outcome") != "not_committed" {
		t.Errorf("rejected reauth write: %d %v", w.Code, w.Header())
	}
	check(`SELECT NOT reauth_required FROM oauth_credentials WHERE credential_id=$1`, id.String())
	exec(drop)
	published := false
	h.reload = func(context.Context) error {
		check(`SELECT reauth_required AND last_error_code='access_token_invalid' FROM oauth_credentials WHERE credential_id=$1`, id.String())
		published = true
		return nil
	}
	if err := h.tick(ctx, time.Now().Add(16*time.Minute)); err == nil || !published {
		t.Fatal("usage rejection not published", err)
	}
	h.reload = nil
	call("quota/reset", 422)
	check(`SELECT count(*)=1 FROM quota_reset_events WHERE credential_id=$1`, id.String())
	exec(`UPDATE oauth_credentials SET updated_at=`+h.now()+`,reauth_required=false,last_error_code=NULL WHERE credential_id=$1`, id.String())
	send = func(o transport.Options, r *http.Request) (*http.Response, error) {
		exec(`UPDATE oauth_credentials SET updated_at=`+h.now()+`,refresh_generation=3,reauth_required=false,refresh_state='idle',last_error_code=NULL,refresh_token='replacement' WHERE credential_id=$1`, id.String())
		return response(map[string]string{"refresh_token": "stale"})
	}
	call("refresh", 409)
	check(`SELECT refresh_generation=3 AND refresh_token='replacement' AND NOT reauth_required FROM oauth_credentials WHERE credential_id=$1`, id.String())
	send = func(transport.Options, *http.Request) (*http.Response, error) {
		res, err := response(map[string]string{"error": "refresh_token_expired"})
		res.StatusCode = http.StatusBadRequest
		return res, err
	}
	call("refresh", 502)
	check(`SELECT reauth_required AND refresh_state='idle' AND refresh_generation=3 AND last_error_code='refresh_token_invalid' FROM oauth_credentials WHERE credential_id=$1`, id.String())
	call("refresh", 422)
	exec(`UPDATE oauth_credentials SET updated_at=`+h.now()+`,refresh_generation=4,reauth_required=false,refresh_state='idle',last_error_code=NULL,refresh_token='reauthorized',access_token_expires_at=`+h.now()+` WHERE credential_id=$1`, id.String())
	send = func(o transport.Options, r *http.Request) (*http.Response, error) {
		return nil, errors.Join(context.DeadlineExceeded, errors.New("secret uncertain"))
	}
	call("refresh", 502)
	send = func(transport.Options, *http.Request) (*http.Response, error) {
		t.Fatal("replayed uncertain refresh")
		return nil, nil
	}
	call("refresh", 422)
	if err := h.tick(ctx, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(`SELECT NOT reauth_required AND refresh_state='uncertain' AND refresh_generation=4 AND last_error_code='refresh_uncertain' FROM oauth_credentials WHERE credential_id=$1`, id.String())
	check(`SELECT count(*)>0 FROM audit_logs WHERE object_id=$1 AND action='refresh_failed' AND after_redacted IS NULL`, id.String())
}

func TestLateRefreshSQLite(t *testing.T) {
	changes := []struct {
		name, update, want string
		retryStatus        int
	}{
		{"replacement_claimed", `refresh_generation=refresh_generation+1,refresh_token='replacement'`,
			`refresh_generation=1 AND refresh_state='uncertain' AND refresh_token='replacement' AND last_error_code='refresh_uncertain' AND deleted_at IS NULL`, 422},
		{"deleted", `deleted_at=ag_now(),refresh_state='idle',refresh_token='deleted',access_token='deleted',id_token='deleted',last_error_code=NULL`,
			`refresh_generation=0 AND refresh_state='idle' AND refresh_token='deleted' AND last_error_code IS NULL AND deleted_at IS NOT NULL`, 404},
	}
	results := []struct {
		name   string
		status int
		reply  func(*http.Request) (*http.Response, error)
	}{
		{"success", 409, func(*http.Request) (*http.Response, error) {
			return response(map[string]string{"refresh_token": "stale"})
		}},
		{"invalid", 502, func(*http.Request) (*http.Response, error) {
			res, err := response(map[string]string{"error": "refresh_token_expired"})
			res.StatusCode = http.StatusBadRequest
			return res, err
		}},
		{"timeout", 502, func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}},
		{"not_sent", 409, func(r *http.Request) (*http.Response, error) {
			return transport.New(transport.Options{Kind: transport.Rust, Socket: filepath.Join(t.TempDir(), "missing.sock")}).RoundTrip(r)
		}},
	}
	for _, change := range changes {
		for _, result := range results {
			t.Run(change.name+"/"+result.name, func(t *testing.T) {
				db := testutil.SQLite(t)
				actor, id := uuid.NewString(), uuid.NewString()
				exec := func(q string, args ...any) {
					t.Helper()
					if _, err := db.Exec(q, args...); err != nil {
						t.Fatal(err)
					}
				}
				exec(`INSERT INTO users(id,display_name,role) VALUES(?,'Admin','admin')`, actor)
				exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls,transport_kind) VALUES(?,'test','oauth','codex','["https://chatgpt.com/backend-api/codex"]','rust')`, id)
				exec(`INSERT INTO oauth_credentials(provider_kind,credential_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at) VALUES('codex',?,'test','workspace','id','access','original',ag_now())`, id)
				h := handler{db: db, sqlite: true, authenticate: func(*http.Request) (auth.Principal, error) { return auth.Principal{Role: "admin", UserID: actor}, nil }}
				calls := 0
				h.network.Send = func(_ transport.Options, r *http.Request) (*http.Response, error) {
					calls++
					exec(`UPDATE oauth_credentials SET updated_at=ag_now(),`+change.update+` WHERE credential_id=? AND refresh_state='uncertain'`, id)
					return result.reply(r)
				}
				mux := http.NewServeMux()
				h.actions(mux)
				for _, want := range []int{result.status, change.retryStatus} {
					w := httptest.NewRecorder()
					mux.ServeHTTP(w, httptest.NewRequest("POST", "/console/v1/routing/upstream-credentials/codex/"+id+"/refresh", nil))
					if w.Code != want || calls != 1 {
						t.Fatalf("HTTP %d, want %d; attempts=%d, want 1", w.Code, want, calls)
					}
				}
				var ok bool
				if err := db.QueryRow(`SELECT NOT reauth_required AND `+change.want+` FROM oauth_credentials WHERE credential_id=?`, id).Scan(&ok); err != nil || !ok {
					t.Fatalf("expected %s: %v", change.want, err)
				}
			})
		}
	}
}
