package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestInvalidStatusProjection(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(600)
		}
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer mock.Close()
	const fallbackID = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, func(snap *routing.Snapshot) {
		generalHTTP(snap)
		snap.Settings.Retry.Enabled = true
		snap.Settings.Retry.Max = 1
		snap.Settings.Retry.Status = []int{502}
		route := snap.Routes[[2]string{"responses", "client-model"}]
		fallback := *route.Candidates[0]
		fallback.ID = fallbackID
		fallback.Priority = 1
		route.Candidates = append(route.Candidates, &fallback)
	})
	h := s.Handler()
	defer s.Close()
	_, err := s.DB.Exec(`INSERT INTO channel_identity_registry(id,label) VALUES ($1,'fallback')`, fallbackID)
	check(t, err)

	send := func() int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, streamRequest(t.Context()))
		return w.Code
	}
	first, second := send(), send()
	check(t, s.Drain(t.Context()))
	var failed, succeeded int
	check(t, s.DB.QueryRow(`SELECT count(*) FILTER (WHERE l.outcome='failed' AND l.response_status_code=502 AND l.upstream_status_code IS NULL AND s.cost_amount='0'),
 count(*) FILTER (WHERE l.outcome='succeeded' AND l.upstream_status_code=200 AND s.cost_amount='0.006')
 FROM request_logs l JOIN request_settlements s ON s.request_id=l.id`).Scan(&failed, &succeeded))
	load := s.Load()
	if first != 502 || second != 200 || calls.Load() != 2 || failed != 1 || succeeded != 1 || load.Ledger.Committed != 2 || load.Routing.InFlight != 0 {
		t.Fatalf("responses %d/%d calls %d failed %d succeeded %d load %+v", first, second, calls.Load(), failed, succeeded, load)
	}
}
