package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestSubscription(t *testing.T) {
	t.Run("go", func(t *testing.T) { subscription(t, "go", filepath.Join(t.TempDir(), "missing.sock")) })
	t.Run("rust", func(t *testing.T) {
		bin := os.Getenv("GATEWAY_TRANSPORT_BIN")
		if bin == "" {
			t.Skip("set GATEWAY_TRANSPORT_BIN to test Rust transport")
		}
		socket := filepath.Join(t.TempDir(), "t.sock")
		cmd := exec.Command(bin, socket)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(socket); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("transport socket unavailable")
			}
			time.Sleep(10 * time.Millisecond)
		}
		subscription(t, "rust", socket)
	})
}

func subscription(t *testing.T, transport, socket string) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var calls, tokenCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			tokenCalls.Add(1)
			fmt.Fprint(w, `{"access_token":"opaque","refresh_token":"refresh","workspace_id":"abc","expires_in":3600}`)
		case "/usage":
			fmt.Fprint(w, `{"allowed":true,"limit_reached":false}`)
		case "/v1/responses":
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer opaque" || r.Header.Get("X-Workspace-ID") != "abc" {
				t.Error("missing OAuth or private workspace identity")
			}
			fmt.Fprint(w, `{"id":"resp_test","model":"upstream-alias","usage":{"input_tokens":4,"output_tokens":1}}`)
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(upstream.URL))
	db, c := consoleConfig(t)
	c.Transport.Socket = socket
	if transport == "go" {
		testutil.SetDefaultTransport(t, db, true, "rust")
	}
	must(auth.BootstrapAdmin(ctx, db, true, "owner@example.test", "Owner", "correct horse battery"))
	s := &relay.Service{DB: db, SQLite: true, Runtime: new(routing.Runtime), TransportSocket: socket}
	must(s.Runtime.Reload(ctx, db, true))
	data := s.Handler()
	defer s.Close()
	console, err := Prepare(c)
	must(err)
	admin := console.Handler(db, true, s.Publish, s)
	var token string
	call := func(method, path, body string, status int, out any, ifMatch ...string) string {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "/console/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if len(ifMatch) != 0 {
			r.Header.Set("If-Match", ifMatch[0])
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		admin.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if out != nil {
			must(json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Header().Get("ETag")
	}
	var login struct {
		Token string `json:"access_token"`
	}
	call("POST", "auth/login", `{"email":"owner@example.test","password":"correct horse battery"}`, 200, &login)
	token = login.Token
	type descriptor struct {
		ID           string
		Operations   []string
		Capabilities map[string]bool
	}
	var providers []descriptor
	call("GET", "system/providers", "", 200, &providers)
	i := slices.IndexFunc(providers, func(p descriptor) bool { return p.ID == providertest.Kind })
	if i < 0 || !slices.Equal(providers[i].Operations, []string{"responses"}) {
		t.Fatal("subscription missing or incorrect operations")
	}
	caps := providers[i].Capabilities
	if !caps["oauth"] || !caps["quota_read"] || caps["quota_reset"] || caps["model_discovery"] {
		t.Fatalf("unexpected capabilities: %v", caps)
	}
	const flows = "routing/upstream-credentials/" + providertest.Kind + "/oauth/flows"
	var flow map[string]string
	call("POST", flows, fmt.Sprintf(`{"label":"subscription","transport_kind":%q}`, transport), 201, &flow)
	link, err := url.Parse(flow["authorization_url"])
	must(err)
	var cred map[string]string
	call("POST", flows+"/"+flow["flow_id"]+"/complete", `{"callback_url":"http://localhost:1455/auth/callback?code=code&state=`+url.QueryEscape(link.Query().Get("state"))+`"}`, 201, &cred)
	_, err = db.Exec(`CREATE TRIGGER reject_first_refresh BEFORE UPDATE OF refresh_state ON oauth_credentials WHEN NEW.refresh_state='uncertain' BEGIN SELECT RAISE(ABORT,'abort initial refresh write'); END`)
	must(err)
	sent := tokenCalls.Load()
	refresh := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, "POST", "/console/v1/routing/upstream-credentials/"+providertest.Kind+"/"+cred["id"]+"/refresh", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		admin.ServeHTTP(w, r)
		return w
	}
	if w := refresh(); w.Code != 502 || w.Header().Get("X-Configuration-Outcome") != "not_committed" || tokenCalls.Load() != sent {
		t.Errorf("initial write failure: %d %v token calls=%d", w.Code, w.Header().Values("X-Configuration-Outcome"), tokenCalls.Load()-sent)
	}
	_, err = db.Exec(`DROP TRIGGER reject_first_refresh`)
	must(err)
	if w := refresh(); w.Code != 204 || w.Header().Get("X-Configuration-Outcome") != "applied" || tokenCalls.Load() != sent+1 {
		t.Fatalf("refresh: %d %v token calls=%d", w.Code, w.Header().Values("X-Configuration-Outcome"), tokenCalls.Load()-sent)
	}
	seed, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	must(err)
	tx, err := db.BeginTx(ctx, nil)
	must(err)
	defer tx.Rollback()
	fixture := strings.Replace(string(seed), "SELECT 'chat_completion' AS op UNION ALL SELECT 'responses'", "SELECT 'responses' AS op", 1)
	for stmt := range strings.SplitSeq(strings.ReplaceAll(fixture, ":mock", "'"+upstream.URL+"'"), ";") {
		if strings.TrimSpace(stmt) != "" {
			_, err = tx.Exec(stmt)
			must(err)
		}
	}
	_, err = tx.Exec(`UPDATE upstream_accesses SET provider_kind=?`, providertest.Kind)
	must(err)
	_, err = tx.Exec(`UPDATE upstream_channels SET credential_id=?`, cred["id"])
	must(err)
	must(tx.Commit())
	must(s.Publish(ctx))
	if got := s.Runtime.Current().Routes[[2]string{"responses", "parity-model"}].Candidates[0].Transport; got != transport {
		t.Fatalf("relay transport=%s, want OAuth transport=%s", got, transport)
	}
	request := func(status int, dispatched int32) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", strings.NewReader(`{"model":"parity-model","input":"hello"}`))
		r.Header.Set("Authorization", "Bearer local-parity-only")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		data.ServeHTTP(w, r)
		if w.Code != status || calls.Load() != dispatched {
			t.Fatalf("responses: %d %s, calls=%d", w.Code, w.Body.String(), calls.Load())
		}
	}
	request(503, 0)
	path := "routing/upstream-credentials/oauth/" + cred["id"]
	var view struct {
		Status    string `json:"auth_status"`
		Transport string `json:"transport_kind"`
	}
	tag := call("GET", path, "", 200, &view)
	if view.Status != "valid" || view.Transport != transport || tag == "" {
		t.Fatalf("auth=%s transport=%s ETag=%s", view.Status, view.Transport, tag)
	}
	call("POST", "routing/upstream-credentials/"+cred["id"]+"/quota/refresh", "", 204, nil)
	// Removing a pin or changing the transport must not invalidate the account's quota.
	for _, choice := range []string{"null", `"` + transport + `"`} {
		tag = call("GET", path, "", 200, &view)
		call("PUT", path, `{"label":"subscription","enabled":true,"proxy_id":null,"quota_threshold_percent":95,"transport_kind":`+choice+`}`, 200, nil, tag)
	}
	request(200, 1)
	must(s.Drain(ctx))
	var id, balance string
	must(db.QueryRow(`SELECT upstream_credential_id,balance_amount FROM request_metering_facts JOIN users ON users.id=request_metering_facts.user_id WHERE outcome='succeeded'`).Scan(&id, &balance))
	if id != cred["id"] || balance != "9.994" {
		t.Fatalf("settlement credential=%s balance=%s", id, balance)
	}
}
