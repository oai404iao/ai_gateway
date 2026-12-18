package discovery

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/store"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDiscovery(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	checkDiscovery(t, "sqlite://"+filepath.Join(dir, "db"), true)
}

func checkDiscovery(t *testing.T, dsn string, sqlite bool) {
	ctx := t.Context()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = settings.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	p := auth.Principal{UserID: uuid.NewString(), Role: "user", AuthVersion: 1}
	if _, err = db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'admin','admin')`, p.UserID); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	published := 0
	doc := `{"p":{"models":{"m":{"cost":{"input":1.1,"output":2.2},"experimental":{"modes":{"fast":{"provider":{"body":{"service_tier":"priority"}},"cost":{"input":2.2,"output":4.4}}}}},"n":{"cost":{"input":1,"output":1}}}}}`
	s := service{db: db, sqlite: sqlite, reload: func(ctx context.Context) error { published++; return nil }, transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://models.dev/api.json" {
			t.Fatal("unexpected destination")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(doc))}, nil
	})}
	s.register(m, func(*http.Request) (auth.Principal, error) { return p, nil })
	call := func(path string, input object, want int) object {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/console/v1/"+path, bytes.NewReader(encode(input)))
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
	if err = db.QueryRow(`SELECT count(*) FROM models`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	v = get()
	call(apply, v, 200)
	call(apply, v, 409)
	call(apply, get(), 200)
	if published != 2 {
		t.Fatal(published)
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
	if _, err = db.Exec(`INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls) VALUES($1,'key','bearer','test',$2)`, id, string(encode([]string{up.URL}))); err != nil {
		t.Fatal(err)
	}
	draft := object{"api_format": "open_ai_responses", "credential_id": id, "base_url": up.URL + "/other"}
	call(discover, draft, 422)
	draft["base_url"] = up.URL
	if len(call(discover, draft, 200)["models"].([]any)) != 1 || seen.Load() != 1 {
		t.Fatal("scope or dedup")
	}
}
