package discovery

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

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
