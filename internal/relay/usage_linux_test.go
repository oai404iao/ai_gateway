package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestUnpricedUsageDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, media, wire, want string
		setup                   func(*routing.Snapshot)
	}{
		{"clamped", "application/json", `{"id":"resp","usage":{"input_tokens":4,"input_tokens_details":{"cached_tokens":40},"output_tokens":1}}`, "partial/4/1", generalHTTP},
		{"missing-output", "application/json", `{"id":"resp","usage":{"input_tokens":4}}`, "partial/4/0", generalHTTP},
		{"long-counter", "application/json", `{"id":"resp","usage":{"input_tokens":` + strings.Repeat("9", 1025) + `,"output_tokens":1}}`, "partial/0/1", generalHTTP},
		{"codex-dual", "text/event-stream", `data: {"type":"response.completed","usage":{"input_tokens":4,"output_tokens":1},"response":{"id":"resp","usage":{"input_tokens":"bad","output_tokens":1}}}` + "\n\n", "partial/0/1", nil},
		{"codex-dual-clamped", "text/event-stream", `data: {"type":"response.completed","usage":{"input_tokens":4,"output_tokens":1},"response":{"id":"resp","usage":{"input_tokens":4,"input_tokens_details":{"cached_tokens":40},"output_tokens":1}}}` + "\n\n", "partial/4/1", nil},
		{"codex-sse", "text/event-stream", `data: {"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":"bad","output_tokens":1}}}` + "\n\n", "partial/0/1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.media)
				io.WriteString(w, tc.wire)
			}))
			defer mock.Close()
			stream := tc.media == "text/event-stream"
			s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, tc.setup)
			defer s.Close()
			store, err := diagnostics.New(t.TempDir(), 1<<20, 7)
			check(t, err)
			defer store.Close()
			s.Diagnostics = store
			s.Runtime.Current().Settings.Diagnostics.Capture = true
			read := diagnosticReader(t, s)
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi","stream":`+strconv.FormatBool(stream)+`}`))
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			check(t, s.Drain(t.Context()))
			var got string
			check(t, s.DB.QueryRow(`SELECT outcome||'/'||usage_state||'/'||
 coalesce(input_tokens,-1)||'/'||coalesce(output_tokens,-1)||'/'||
 amount_state||'/'||coalesce(calculated_amount,'?')||'/'||
 (SELECT count(*) FROM request_settlements)||'/'||(SELECT quota_used_amount FROM api_keys) FROM request_metering_facts`).Scan(&got))
			t.Log(w.Code, got)
			if strings.HasSuffix(tc.name, "clamped") {
				var id string
				check(t, s.DB.QueryRow(`SELECT id FROM request_metering_facts`).Scan(&id))
				v := read(id)
				if v["trigger_kind"] != "usage_clamped" || v["usage_diagnostic"].(map[string]any)["was_clamped"] != true {
					t.Fatal(v)
				}
			}
			if w.Code != 200 || w.Body.String() != tc.wire || got != "succeeded/"+tc.want+"/unknown/?/0/0" {
				t.Fatalf("body=%s facts=%s", w.Body, got)
			}
		})
	}
}
