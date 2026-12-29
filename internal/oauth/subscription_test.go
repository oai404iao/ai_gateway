package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestAutomaticRefreshWithFreshQuota(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var refreshes, reads atomic.Int32
	var rotation quotaBarrier
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			refreshes.Add(1)
			rotation.wait()
			io.WriteString(w, `{"access_token":"rotated","refresh_token":"next","workspace_id":"abc","expires_in":3600}`)
		case "/usage":
			reads.Add(1)
			if r.Header.Get("Authorization") != "Bearer rotated" || r.Header.Get("X-Workspace-ID") != "abc" {
				t.Error("quota read did not use refreshed credentials")
			}
			io.WriteString(w, `{"allowed":true}`)
		case "/v1/responses":
			io.WriteString(w, `{"model":"upstream-alias","usage":{"input_tokens":4,"output_tokens":1}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(server.URL))
	db := testutil.SQLite(t)
	svc := &relay.Service{DB: db, SQLite: true, Runtime: new(routing.Runtime)}
	ctx = routing.WithRuntime(ctx, svc.Runtime)
	h := handler{db: db, sqlite: true, reload: svc.Reload}
	seed, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	must(err)
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	defer tx.Rollback()
	fixture := strings.Replace(string(seed), "SELECT 'chat_completion' AS op UNION ALL SELECT 'responses'", "SELECT 'responses' AS op", 1)
	_, err = tx.Exec(strings.ReplaceAll(fixture, ":mock", "'"+server.URL+"'"))
	must(err)
	id := uuid.NewString()
	var revision string
	must(tx.QueryRow(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls) VALUES(?, 'subscription','oauth',?,json_array(?)) RETURNING revision`, id, providertest.Kind, server.URL).Scan(&revision))
	now := time.Now()
	_, err = tx.Exec(`INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,access_token,refresh_token,last_refreshed_at,access_token_expires_at)
 VALUES(?, '{"workspace_id":"abc"}',?,'subscription','abc','old','initial',ag_now(),?)`, providertest.Kind, id, h.stamp(now.Add(3*time.Minute)))
	must(err)
	_, err = tx.Exec(`UPDATE upstream_accesses SET provider_kind=?,updated_at=ag_now()`, providertest.Kind)
	must(err)
	_, err = tx.Exec(`UPDATE upstream_channels SET credential_id=?,updated_at=ag_now()`, id)
	must(err)
	must(quota.Apply(ctx, tx, true, id, revision, provider.QuotaSnapshot{
		ObservedAt: now.Add(-time.Minute), Funding: []provider.FundingSource{{ID: "plan", Kind: "subscription", Availability: "available"}},
	}, now.Add(19*time.Minute)))
	must(tx.Commit())
	must(svc.Reload(ctx))
	gateway := svc.Handler()
	defer svc.Close()
	request := func(want int32) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", strings.NewReader(`{"model":"parity-model","input":"hello"}`))
		r.Header.Set("Authorization", "Bearer local-parity-only")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, r)
		t.Logf("HTTP=%d refreshes=%d reads=%d available=%t", w.Code, refreshes.Load(), reads.Load(), svc.Runtime.Status().Available)
		if w.Code != 200 || refreshes.Load() != want || reads.Load() != want {
			t.Errorf("want HTTP 200, %d refreshes and quota reads; got %s", want, w.Body.String())
		}
	}
	request(0)
	must(h.tick(ctx, now))
	request(1)
	must(h.tick(ctx, now.Add(time.Minute)))
	request(1)
	must(svc.Drain(ctx))

	err = rotation.stopDuring(t, routing.WithProcessLifetime(ctx), func(work context.Context) error {
		return h.tick(work, now.Add(time.Hour))
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancelled quota follow-up, got %v", err)
	}
	var generation int
	var state string
	must(db.QueryRow(`SELECT refresh_generation,refresh_state FROM oauth_credentials WHERE credential_id=?`, id).Scan(&generation, &state))
	_, err = quota.Get(ctx, db, id, time.Now())
	t.Logf("SQL generation=%d state=%s rotations=%d reads=%d", generation, state, refreshes.Load(), reads.Load())
	if generation != 2 || state != "idle" || refreshes.Load() != 2 || reads.Load() != 1 || !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("lost sent refresh or inherited previous quota", err)
	}
}

func TestOpaqueSubscription(t *testing.T) {
	testOpaqueSubscription(t, testutil.SQLite(t), true)
}

func TestOpaqueSubscriptionPostgres(t *testing.T) { postgresTest(t, testOpaqueSubscription) }

func testOpaqueSubscription(t *testing.T, db *sql.DB, sqlite bool) {
	var calls atomic.Int32
	var delayed quotaBarrier
	server := providertest.TrackConnections(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/token":
			if r.FormValue("grant_type") == "refresh_token" {
				if r.FormValue("refresh_token") != "initial" && r.FormValue("refresh_token") != "next" {
					t.Error("wrong refresh token")
				}
				io.WriteString(w, `{"access_token":"rotated","refresh_token":"next","workspace_id":"abc","expires_in":3600}`)
				return
			}
			io.WriteString(w, `{"access_token":"opaque","refresh_token":"initial","workspace_id":"abc","expires_in":3600}`)
		case "/usage":
			if r.Header.Get("Authorization") != "Bearer rotated" || r.Header.Get("X-Workspace-ID") != "abc" {
				t.Error("wrong workspace or token")
			}
			if delayed.wait() {
				io.WriteString(w, `{"allowed":true}`)
				return
			}
			io.WriteString(w, `{"allowed":true,"limit_reached":true}`)
		default:
			t.Errorf("unexpected maintenance target %s", r.URL.Path)
		}
	})
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(server.URL))
	admin := auth.Principal{UserID: uuid.NewString(), SessionID: uuid.NewString(), Role: "admin", AuthVersion: 1}
	h := handler{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return admin, nil }}
	h.network.Socket = os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
	if h.network.Socket != "" {
		set := `jsonb_set(value,'{upstream,maintenance_transport}','"rust"')`
		if sqlite {
			set = `json_set(value,'$.upstream.maintenance_transport','rust')`
		}
		if _, err := db.Exec(`UPDATE system_settings SET value=` + set + `,updated_at=` + h.now() + ` WHERE setting_key='forwarding_policy'`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'Owner','admin')`, admin.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at) VALUES($1,$2,$3,$4)`, admin.SessionID, admin.UserID, make([]byte, 32), h.stamp(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.register(mux)
	h.actions(mux)
	call := func(kind, path, body string, want int) map[string]string {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", "/console/v1/routing/upstream-credentials/"+kind+"/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		var out map[string]string
		if want != 204 && json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("invalid response")
		}
		return out
	}
	const kind = providertest.Kind
	flow := call(kind, "oauth/flows", `{"label":"subscription"}`, 201)
	authURL, err := url.Parse(flow["authorization_url"])
	if err != nil {
		t.Fatal(err)
	}
	complete := "oauth/flows/" + flow["flow_id"] + "/complete"
	callback := `{"callback_url":"http://localhost:1455/auth/callback?code=code&state=` + authURL.Query().Get("state") + `"}`
	call("codex", complete, callback, 410)
	id := call(kind, complete, callback, 201)["id"]
	call(kind, complete, callback, 410)
	call("codex", id+"/refresh", "", 404)
	call(id, "quota/reset", `{"confirm":true,"benefit_id":"quota_reset"}`, 422)
	call(kind, id+"/refresh", "", 204)
	call(id, "quota/refresh", "", 204)
	if err = h.tick(t.Context(), time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err = db.QueryRow(`SELECT provider_kind=$1 AND access_token='rotated' AND id_token='' AND refresh_generation=1 AND NOT reauth_required AND refresh_state='idle' AND access_token_expires_at>$2 AND available_models='[]' FROM oauth_credentials WHERE credential_id=$3`, kind, h.stamp(time.Now()), id).Scan(&ok); err != nil || !ok || calls.Load() != 3 {
		t.Fatalf("subscription state: %v, %v, calls=%d", ok, err, calls.Load())
	}

	observed, err := quota.Get(ctx, db, id, time.Now())
	if err != nil || len(observed.Snapshot.Funding) != 1 || observed.Snapshot.Funding[0].Availability != "exhausted" {
		t.Fatalf("missing exhausted snapshot: %+v %v", observed, err)
	}
	call(kind, id+"/refresh", "", 204)
	if _, err := quota.Get(ctx, db, id, time.Now()); !errors.Is(err, sql.ErrNoRows) {
		t.Error("old observation still trusted", err)
	}
	if err := h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	current, err := quota.Get(ctx, db, id, time.Now())
	if err != nil || current.Revision == observed.Revision || !current.Snapshot.ObservedAt.After(observed.Snapshot.ObservedAt) || len(current.Snapshot.Funding) != 1 || current.Snapshot.Funding[0].Availability != "exhausted" {
		t.Errorf("quota not reobserved after rotation: %v", err)
	}
	delayed.check(t, ctx, h, id, func() {
		if _, err := db.Exec(`UPDATE oauth_credentials SET access_token='replacement',refresh_generation=refresh_generation+1,updated_at=`+h.now()+` WHERE credential_id=$1`, id); err != nil {
			t.Fatal(err)
		}
	})
	ctx = provider.WithRegistry(t.Context(), builtin.New(profileSubscription{providertest.Provider{Base: server.URL}}))
	call(kind, id+"/refresh", "", 502)
	call(kind, id+"/refresh", "", 422)
	server.Check(t, 1, 2, 3, 4, 5, 6, 7)
	server.CheckReturned(t, h.network.Socket)
	if calls.Load() != 7 {
		t.Fatal("replayed refresh after rotation")
	}
}

type profileSubscription struct{ providertest.Provider }

func (p profileSubscription) Refresh(ctx context.Context, s http.RoundTripper, refresh string, a provider.Account) (provider.Tokens, error) {
	tokens, err := p.Provider.Refresh(ctx, s, refresh, a)
	if err != nil {
		return provider.Tokens{}, err
	}
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	req, err := http.NewRequestWithContext(expired, http.MethodGet, p.Base+"/me", nil)
	if err != nil {
		return provider.Tokens{}, err
	}
	res, err := s.RoundTrip(req)
	if err != nil {
		return provider.Tokens{}, err
	}
	res.Body.Close()
	return tokens, nil
}
