package discovery

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type rotatingAccount struct {
	codex.Provider
	rotate func()
}

func (p rotatingAccount) DefaultSettings() json.RawMessage {
	p.rotate()
	return p.Provider.DefaultSettings()
}

func TestDiscoveryTransport(t *testing.T) {
	s := service{db: testutil.SQLite(t), sqlite: true}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const base = "https://models.test"
	key, account := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES(?,'anonymous','general',?)`, uuid.NewString(), base)
	exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,secret,allowed_base_urls,transport_kind) VALUES
		(?,'key','bearer','general','test',?,'rust'),(?,'account','oauth','codex',NULL,?,'go')`,
		key, string(encode([]string{base})), account, string(encode([]string{codex.ResponsesBase})))
	exec(`INSERT INTO oauth_credentials(credential_id,provider_kind,label,user_id,id_token,access_token,refresh_token,last_refreshed_at)
		VALUES(?,'codex','account','user','fixture','fixture','fixture',ag_now())`, account)
	s.network.Socket = "/test/transport.sock"
	var sent []string
	s.network.Send = func(opts transport.Options, r *http.Request) (*http.Response, error) {
		if opts.Socket != s.network.Socket || !strings.HasPrefix(opts.PoolScope, "maintenance:") {
			t.Fatal("wrong transport socket or pool")
		}
		sent = append(sent, opts.Kind)
		body := `{"data":[{"id":"general"}]}`
		if strings.HasSuffix(r.URL.Path, "/codex/models") {
			if r.Header.Get("Authorization") == "Bearer rotated" && (opts.Kind != "rust" || opts.Proxy == nil) {
				t.Fatal("discovery combined a new OAuth token with the old network policy")
			}
			body = `{"models":[{"slug":"codex"}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	ctx := t.Context()
	check := func(credential any, want string) {
		t.Helper()
		sent = nil
		_, err := s.discover(ctx, encode(object{"api_format": "open_ai_responses", "credential_id": credential, "base_url": base}))
		if err != nil || !slices.Equal(sent, []string{want}) {
			t.Fatalf("discover %v: sent %v (%v), want %s", credential, sent, err, want)
		}
	}
	check(nil, "go")
	check(key, "rust")
	testutil.SetDefaultTransport(t, s.db, s.sqlite, "rust")
	check(nil, "rust")
	// Commit a reauthorization after the credential lookup, before the provider builds its request.
	registry, err := provider.NewRegistry(rotatingAccount{rotate: sync.OnceFunc(func() {
		exec(`BEGIN;
		 INSERT INTO proxies(id,name,proxy_url) VALUES('edcf386e-9553-48a0-a051-89a4f3488a3c','new','http://proxy.test:8080');
		 UPDATE upstream_credentials SET transport_kind='rust',proxy_id='edcf386e-9553-48a0-a051-89a4f3488a3c',updated_at=ag_now() WHERE kind='oauth';
		 UPDATE oauth_credentials SET access_token='rotated',updated_at=ag_now(); COMMIT`)
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx = provider.WithRegistry(ctx, registry)
	check(account, "go")
	check(account, "rust")
	ctx = t.Context()
	exec(`UPDATE upstream_credentials SET transport_kind=NULL,updated_at=ag_now()`)
	check(account, "rust")
	check(key, "rust")
}

func TestDiscoverNativeModels(t *testing.T) {
	s := service{db: testutil.SQLite(t), sqlite: true}
	for _, tc := range []struct {
		format, path, header, version string
		cursor, token, first, second  string
		want                          []string
	}{
		{
			format: "gemini_generate_content", path: "/v1beta/models", header: "X-Goog-Api-Key", cursor: "pageToken", token: "a+/=&b",
			first: `{"models":[{"name":"models/gemini-flash","supportedGenerationMethods":["countTokens","generateContent"]},
				{"name":"models/embedding","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"a+/=&b"}`,
			second: `{"models":[{"name":"models/gemini-flash"},{"name":"models/gemini-pro"}]}`,
			want:   []string{"gemini-flash", "gemini-pro"},
		},
		{
			format: "anthropic_messages", path: "/v1/models", header: "X-Api-Key", version: "2023-06-01", cursor: "after_id", token: "claude-first",
			first:  `{"data":[{"id":"claude-first"}],"has_more":true,"last_id":"claude-first"}`,
			second: `{"data":[{"id":"claude-next"}],"has_more":false,"last_id":"claude-next"}`,
			want:   []string{"claude-first", "claude-next"},
		},
	} {
		t.Run(tc.format, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/prefix"+tc.path || r.Header.Get(tc.header) != "configured" ||
					r.Header.Get("Authorization") != "" || r.Header.Get("Anthropic-Version") != tc.version || r.Header.Get("X-Layer") != "draft" {
					t.Errorf("unexpected model discovery request: %s %s, version %q", r.Method, r.URL.Path, r.Header.Get("Anthropic-Version"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.URL.RawQuery == "" {
					_, _ = io.WriteString(w, tc.first)
					return
				}
				if q := r.URL.Query(); len(q) != 1 || q.Get(tc.cursor) != tc.token {
					t.Error("unexpected pagination query")
				}
				_, _ = io.WriteString(w, tc.second)
			}))
			defer up.Close()
			base, id := up.URL+"/prefix", uuid.NewString()
			if _, err := s.db.Exec(`INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls) VALUES($1,$2,'header',$3,'configured',$4)`, id, tc.format, tc.header, string(encode([]string{base}))); err != nil {
				t.Fatal(err)
			}
			result, err := s.discover(t.Context(), encode(object{
				"api_format": tc.format, "credential_id": id, "base_url": base,
				"override_document": object{"version": 2, "api_format": tc.format, "request_headers": object{"set": object{"X-Layer": "draft"}}},
			}))
			got, _ := result["models"].([]string)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("models = %v, %v; want %v", result, err, tc.want)
			}
		})
	}
}
