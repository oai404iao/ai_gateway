package discovery

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDiscovery(t *testing.T) {
	checkDiscovery(t, testutil.SQLite(t), true)
}

func TestDiscoveryPostgres(t *testing.T) {
	checkDiscovery(t, testutil.Postgres(t), false)
}

func checkDiscovery(t *testing.T, db *sql.DB, sqlite bool) {
	p := auth.Principal{UserID: uuid.NewString(), SessionID: uuid.NewString(), Role: "user", AuthVersion: 1}
	if _, err := db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'admin','admin')`, p.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at) VALUES($1,$2,$3,'2099-01-01T00:00:00.000000Z')`, p.SessionID, p.UserID, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	published := 0
	doc := `{"p":{"models":{"m":{"cost":{"input":1.1,"output":2.2,"tiers":[{"tier":{"type":"context","size":200001},"input":6,"cache_read":0.6,"cache_write":7.5,"output":22.5}]},"experimental":{"modes":{
		"fast":{"provider":{"body":{"service_tier":"priority"}},"cost":{"input":2.2,"output":4.4}},
		"auto":{"provider":{"body":{"service_tier":"AUTO"}},"cost":{"input":3.3,"output":6.6}}
	}}},"n":{"cost":{"input":1,"output":1}}}}}`
	s := service{db: db, sqlite: sqlite, reload: func(ctx context.Context) error { published++; return nil }, transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		body := doc
		switch r.URL.String() {
		case "https://models.dev/api.json":
		case "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json":
			body = `{"m":{"litellm_provider":"p","input_cost_per_token":3e-6,"cache_creation_input_token_cost":3.75e-6,"output_cost_per_token":15e-6}}`
		case "https://ai-gateway.vercel.sh/v1/models":
			body = `{"data":[{"id":"p/m","pricing":{"input":"0.000004","input_cache_write":"0.000005","output":"0.00002"}}]}`
		default:
			t.Fatal("unexpected destination")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	s.register(m, func(*http.Request) (auth.Principal, error) { return p, nil })
	call := func(path string, input object, want int) object {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/console/v1/"+path, bytes.NewReader(encode(input)))
		r.Header.Set("Content-Type", "application/json")
		m.ServeHTTP(w, r)
		var out object
		if !decode(w.Body.Bytes(), &out) || w.Code != want {
			t.Fatalf("%s %d %s", path, w.Code, w.Body.String())
		}
		return out
	}
	const preview = "catalog/models/sync/preview"
	const apply = "catalog/models/import"
	const discover = "routing/channels/models/discover"
	call(preview, object{}, 403)
	p.Role = "admin"
	get := func() object {
		rows := call(preview, object{}, 200)["models"].([]any)
		if len(rows) != 2 {
			t.Fatal(rows)
		}
		list := []object{}
		for _, raw := range rows {
			row := raw.(object)
			list = append(list, object{"provider_id": "p", "model_id": row["model_id"], "preview_token": row["preview_token"]})
		}
		return object{"selections": list}
	}
	first := call(preview, object{}, 200)["models"].([]any)[0].(object)
	services := first["advanced_billing"].(object)["service_tiers"].([]any)
	if len(services) != 1 || services[0].(object)["multiplier"] != "2" {
		t.Fatal(services)
	}
	v := get()
	doc = strings.Replace(doc, `"input":1,`, `"input":2,`, 1)
	call(apply, v, 409)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM models`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	v = get()
	call(apply, v, 200)
	call(apply, v, 409)
	call(apply, get(), 200)
	if published != 2 {
		t.Fatal(published)
	}
	wantPolicy := first["advanced_billing"].(object)
	if len(wantPolicy["long_context_tiers"].([]any)) != 1 {
		t.Fatal(wantPolicy)
	}
	for _, src := range []struct{ name, write string }{{SourceLiteLLM, "3.75"}, {SourceVercel, "5"}} {
		row := call(preview, object{"source": src.name}, 200)["models"].([]any)[0].(object)
		if row["action"] != "price_update" || row["cache_write_unit_price"] != src.write || !bytes.Equal(encode(row["advanced_billing"]), encode(wantPolicy)) {
			t.Fatalf("%s preview: %v", src.name, row)
		}
		selection := object{"provider_id": "p", "model_id": "m", "preview_token": row["preview_token"]}
		call(apply, object{"source": src.name, "selections": []object{selection}}, 200)
		var raw []byte
		var policy object
		if err := db.QueryRow(`SELECT advanced_billing FROM models WHERE source_model_id='m' AND cache_write_unit_price=$1`, src.write).Scan(&raw); err != nil || !decode(raw, &policy) || !bytes.Equal(encode(policy), encode(wantPolicy)) {
			t.Fatalf("%s stored policy: %s (%v)", src.name, raw, err)
		}
	}
	var seen atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if r.Header.Get("Authorization") != "Bearer test" || r.URL.Path != "/v1/models" {
			w.WriteHeader(403)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"m"},{"id":"m"}]}`)
	}))
	defer up.Close()
	id := uuid.NewString()
	if _, err := db.Exec(`INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) VALUES($1,'key','bearer','test',$2)`, id, string(encode([]string{up.URL}))); err != nil {
		t.Fatal(err)
	}
	draft := object{"api_format": "open_ai_responses", "credential_id": id, "base_url": up.URL + "/other"}
	call(discover, draft, 422)
	draft["base_url"] = up.URL
	draft["provider_kind"] = "unregistered"
	call(discover, draft, 422)
	draft["provider_kind"] = "general"
	draft["connect_timeout_ms"] = int64(2147483648)
	call(discover, draft, 422)
	draft["connect_timeout_ms"] = 10000
	draft["response_header_timeout_ms"] = 0
	call(discover, draft, 422)
	draft["response_header_timeout_ms"] = 5000
	if len(call(discover, draft, 200)["models"].([]any)) != 1 || seen.Load() != 1 {
		t.Fatal("scope or dedup")
	}
}

func TestSearchOnlyDiscovery(t *testing.T) {
	d := provider.Descriptor{Operations: map[string]provider.OperationSpec{"web_search": {Credentials: []string{"oauth"}}}}
	if !allows(d, "open_ai_responses", "oauth") || allows(d, "open_ai_chat_completions", "oauth") || allows(d, "open_ai_responses", "bearer") {
		t.Fatal("discovery must match both the operation format and its credential policy")
	}
}
