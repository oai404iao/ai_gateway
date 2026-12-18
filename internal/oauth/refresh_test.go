package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/store"
)

type refreshControl struct {
	mockChild
	call func(string, map[string]any, any) (any, error)
}

func (c *refreshControl) ControlProxy(ctx context.Context, command string, args, proxy, out any) error {
	if command == "oauth.endpoints/v1" {
		return c.mockChild.ControlProxy(ctx, command, args, proxy, out)
	}
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var wire map[string]any
	if err = json.Unmarshal(b, &wire); err != nil {
		return err
	}
	result, err := c.call(command, wire, proxy)
	if err != nil {
		return err
	}
	b, err = json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
func TestRefreshSQLite(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testRefresh(t, db, true)
	if _, err = db.Exec(`INSERT INTO _gateway_codex_operations(credential_id,attempt_id,kind,generation) SELECT channel_id,$1,'refresh',refresh_generation FROM codex_oauth_credentials`, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if CheckLegacyOperations(t.Context(), db, true) == nil {
		t.Fatal("allowed startup with unresolved legacy refresh")
	}
	var pending int
	if err = db.QueryRow(`SELECT count(*) FROM _gateway_codex_operations`).Scan(&pending); err != nil || pending != 1 {
		t.Fatal("legacy operation must remain intact")
	}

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
	child := &refreshControl{}
	h := handler{db: db, sqlite: sqlite, child: child, authenticate: func(*http.Request) (auth.Principal, error) { return auth.Principal{Role: "admin", UserID: actor}, nil }}
	exec(`INSERT INTO users(id,display_name,role) VALUES($1,'Admin','admin')`, actor)
	rules := `{"api.example.test"}`
	if sqlite {
		rules = `["api.example.test"]`
	}
	exec(`INSERT INTO proxies(id,name,proxy_url,no_proxy_hosts) VALUES($1,'test','http://proxy.test:8080',$2)`, proxy, rules)
	exec(`INSERT INTO upstream_credentials(id,name,kind,connector_kind,allowed_base_urls) VALUES($1,'test','codex_oauth','codex','["https://api.example.test/allowed"]')`, id.String())
	exec(`INSERT INTO codex_oauth_credentials(channel_id,label,proxy_id,account_id,user_id,id_token,access_token,refresh_token,last_refreshed_at) VALUES($1,'test',$2,'workspace','test-user','old-id','old-access','old-refresh',$3)`, id.String(), proxy, h.stamp(time.Now().Add(-10*24*time.Hour)))
	var calls int
	child.call = func(cmd string, in map[string]any, p any) (any, error) {
		switch cmd {
		case "oauth.refresh/v1":
			calls++
			if in["refresh_token"] != "old-refresh" || p.(map[string]any)["url"] != "http://proxy.test:8080" {
				t.Fatal("incorrect refresh input")
			}
			check(`SELECT reauth_required AND runtime_status='unavailable' AND last_error_code='refresh_uncertain' FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
			return map[string]string{"access_token": "new-access", "refresh_token": "new-refresh", "id_token": "new-id"}, nil
		case "parse_identity":
			if in["token"] != "new-id" || p != nil {
				t.Fatal("identity input")
			}
			return map[string]any{"user_id": "test-user", "account_id": "workspace", "is_fedramp": true, "plan_type": "plus"}, nil
		case "parse_expiration":
			if in["token"] != "new-access" || p != nil {
				t.Fatal("expiry input")
			}
			return time.Now().Add(time.Hour), nil
		case "quota", "quota_reset":
			if p != nil || in["access_token"] != "new-access" || in["is_fedramp"] != true || in["account_id"] != "workspace" {
				t.Fatal("quota input or no-proxy rule")
			}
			if cmd == "quota_reset" {
				if uuid.Validate(in["redeem_request_id"].(string)) != nil {
					t.Fatal("invalid redemption id")
				}
				return map[string]any{"outcome": "reset", "windows_reset": 1}, nil
			}
			return map[string]any{"allowed": true, "limit_reached": false, "primary_used_percent": 96, "primary_window_seconds": 18000, "primary_reset_at": time.Now().Add(time.Hour), "reset_credits_available": 1}, nil
		default:
			t.Fatalf("unexpected command %s", cmd)
			return nil, nil
		}
	}
	if err := h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	check(`SELECT refresh_generation=1 AND NOT reauth_required AND last_error_code IS NULL AND access_token='new-access' AND refresh_token='new-refresh' AND plan_type='plus' AND access_token_expires_at IS NOT NULL FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
	if _, err := h.execute(ctx, id, "refresh", "", 0); err != nil || calls != 1 {
		t.Fatal("stale worker replay")
	}
	mux := http.NewServeMux()
	h.actions(mux)
	call := func(path string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/console/v1/routing/upstream-credentials/codex/"+id.String()+"/"+path, nil))
		if w.Code != status || strings.Contains(w.Body.String(), "secret") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d, expected %d", w.Code, status)
		}
		return w.Body.String()
	}
	call("quota/refresh", 204)
	check(`SELECT runtime_status='draining' AND quota_reset_credits_available=1 FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
	var reset struct {
		Correlation string `json:"correlation_id"`
		Refreshed   bool   `json:"quota_refreshed"`
	}
	if json.Unmarshal([]byte(call("quota/reset", 200)), &reset) != nil || !reset.Refreshed {
		t.Fatal("reset response")
	}
	check(`SELECT count(*)=1 FROM codex_quota_reset_events WHERE credential_id=$1 AND correlation_id=$2 AND windows_reset=1 AND outcome='reset'`, id.String(), reset.Correlation)
	check(`SELECT count(*)=2 FROM audit_logs WHERE actor_user_id=$1 AND correlation_id=$2 AND action IN ('quota_reset_requested','reset_quota')`, actor, reset.Correlation)
	child.call = func(cmd string, in map[string]any, p any) (any, error) {
		if cmd != "oauth.refresh/v1" || in["refresh_token"] != "new-refresh" {
			t.Fatal("stale refresh token")
		}
		return nil, connector.ErrUnavailable
	}
	call("refresh", 502)
	check(`SELECT NOT reauth_required AND runtime_status='draining' AND refresh_generation=1 FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
	child.call = func(cmd string, in map[string]any, p any) (any, error) {
		return map[string]string{"refresh_token": "rotated"}, nil
	}
	call("refresh", 204)
	check(`SELECT refresh_generation=2 AND access_token='new-access' AND refresh_token='rotated' AND access_token_expires_at IS NOT NULL FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
	child.call = func(cmd string, in map[string]any, p any) (any, error) {
		exec(`UPDATE codex_oauth_credentials SET updated_at=`+h.now()+`,refresh_generation=3,reauth_required=false,last_error_code=NULL,refresh_token='replacement' WHERE channel_id=$1`, id.String())
		return map[string]string{"refresh_token": "stale"}, nil
	}
	call("refresh", 502)
	check(`SELECT refresh_generation=3 AND refresh_token='replacement' AND NOT reauth_required FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
	child.call = func(cmd string, in map[string]any, p any) (any, error) { return nil, errors.New("secret uncertain") }
	call("refresh", 502)
	child.call = func(string, map[string]any, any) (any, error) { t.Fatal("replayed uncertain refresh"); return nil, nil }
	call("refresh", 422)
	if err := h.tick(ctx, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(`SELECT reauth_required AND runtime_status='unavailable' AND last_error_code='refresh_uncertain' FROM codex_oauth_credentials WHERE channel_id=$1`, id.String())
	check(`SELECT count(*)>0 FROM audit_logs WHERE object_id=$1 AND action='refresh_failed' AND after_redacted IS NULL`, id.String())
}
