package relay_test

import (
	"context"
	"database/sql"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
)

func TestObservationBackpressure(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := singleSlotService(t, u.server(t, &u).URL)
	store, err := diagnostics.New(t.TempDir(), 1, 7)
	check(t, err)
	defer store.Close()
	s.Diagnostics = store
	s.Runtime.Current().Settings.Diagnostics.Full = true
	h := s.Handler()
	defer s.Close()

	key := s.Runtime.Current().Authenticate("local-parity-only")
	now := time.Now()
	e := ledger.Event{UserID: key.User, APIKeyID: key.ID, Operation: "responses", ClientModel: "backlog", StartedAt: now, CompletedAt: now,
		Outcome: "failed", UpstreamOutcome: "failed", DeliveryOutcome: "delivered", UsageState: "missing", StatusCode: 503}
	entries := make([]requestlog.LogEntry, requestlog.Capacity+1)
	for i := range entries {
		e.ID = uuid.NewString()
		check(t, e.Meter())
		entries[i] = requestlog.NewEntry(e, requestlog.Client{})
	}

	// Take the only DB connection after commit so the log writer can't drain the queue.
	s.DB.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var held *sql.Conn
	s.Ledger.OnSettled = func(id string, used *big.Rat) {
		s.State.Settled(id, used)
		held, err = s.DB.Conn(ctx)
		check(t, err)
		s.Logs.TryEnqueue(entries[0])
		for s.Logs.Stats().Depth != 0 && ctx.Err() == nil {
			runtime.Gosched()
		}
		for _, entry := range entries[1:] {
			s.Logs.TryEnqueue(entry)
		}
	}
	w := postPermit(h)
	stats := s.Logs.Stats()
	if held == nil {
		t.Fatalf("settlement not observed: %d %s", w.Code, w.Body)
	}
	check(t, held.Close())
	for s.Logs.Stats().Depth > 0 && ctx.Err() == nil {
		s.Logs.Drain(ctx)
	}
	check(t, ctx.Err())
	check(t, s.Drain(ctx))
	var amount float64
	check(t, s.DB.QueryRow(`SELECT quota_used_amount FROM api_keys WHERE NOT EXISTS (SELECT 1 FROM request_intents)
 AND (SELECT count(*) FROM request_settlements)=1 AND NOT EXISTS (SELECT 1 FROM request_logs WHERE client_model='client-model')`).Scan(&amount))
	t.Logf("status=%d calls=%d logs=%+v after drain=%+v charged=%g", w.Code, u.calls.Load(), stats, s.Logs.Stats(), amount)
	if w.Code != 200 || w.Body.String() != `{"id":"resp_1","usage":{"input_tokens":4,"output_tokens":1}}` || u.calls.Load() != 1 ||
		amount != .006 || stats != (requestlog.Stats{Depth: requestlog.Capacity, Dropped: 1}) {
		t.Fatalf("body=%s logs=%+v", w.Body, stats)
	}
}

func TestFinancialFailurePausesAdmission(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer mock.Close()
	s := fixtureService(t, t.Context(), mock.URL, "codex", `{"account_id":"mock-account"}`, false, generalHTTP)
	defer s.Close()
	h := s.Handler()
	key := s.Runtime.Current().Authenticate("local-parity-only")
	key.Quota = big.NewRat(6, 1000)
	_, err := s.DB.Exec(`CREATE TRIGGER stop_finance BEFORE DELETE ON request_intents BEGIN SELECT RAISE(ABORT,'commit unavailable'); END`)
	check(t, err)
	request := func() int {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
		r.Header.Set("Authorization", "Bearer local-parity-only")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	state := func() string {
		var v string
		check(t, s.DB.QueryRow(`SELECT quota_used_amount||'/'||(SELECT count(*) FROM request_settlements)||'/'||(SELECT count(*) FROM request_intents) FROM api_keys`).Scan(&v))
		return v
	}
	a := request()
	b := request()
	if a != 200 || b != 503 || calls.Load() != 1 || state() != "0/0/1" || s.Ledger.Stats().Pending != 1 {
		t.Fatal(a, b, calls.Load(), state())
	}
	_, err = s.DB.Exec(`DROP TRIGGER stop_finance`)
	check(t, err)
	s.Logs.Drain(t.Context())
	if s.Logs.Stats().Written != 1 {
		t.Fatal(s.Logs.Stats())
	}
	// Repeated log failures keep the writer in backoff beyond the drain budget.
	for range 26 {
		s.Logs.TryEnqueue(requestlog.NewEntry(ledger.Event{}, requestlog.Client{}))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	check(t, s.Drain(ctx))
	if state() != "0.006/1/0" || request() != 429 || calls.Load() != 1 || !s.Ledger.Stats().Available {
		t.Fatal(state(), calls.Load(), s.Ledger.Stats())
	}
	s.Logs.Drain(t.Context())
}
