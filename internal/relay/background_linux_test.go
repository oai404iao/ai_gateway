package relay_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
)

func TestIndependentFinancialRetry(t *testing.T) {
	t.Parallel()
	if os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	for _, blocked := range []struct{ table, operation string }{{"system_settings", "SELECT"}, {"request_metering_facts", "INSERT"}} {
		t.Run(blocked.table, func(t *testing.T) {
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"first","usage":{"input_tokens":4,"output_tokens":1}}`)
			}))
			defer mock.Close()
			s := publicationService(t, mock.URL)
			h := s.Handler()
			defer s.Close()
			_, err := s.DB.Exec(`CREATE FUNCTION rejectdelete() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'test'; END;$$; CREATE TRIGGER pause BEFORE DELETE ON request_intents FOR EACH ROW EXECUTE FUNCTION rejectdelete()`)
			check(t, err)
			if w := postPermit(h); w.Code != 200 || s.Ledger.Stats().Pending != 1 {
				t.Fatal(w.Code, s.Ledger.Stats())
			}
			var id string
			check(t, s.DB.QueryRow(`SELECT id FROM request_intents`).Scan(&id))
			_, err = s.DB.Exec(`DROP TRIGGER pause ON request_intents`)
			check(t, err)
			tx, err := s.DB.Begin()
			check(t, err)
			defer tx.Rollback()
			_, err = tx.Exec(`LOCK TABLE ` + blocked.table + ` IN ACCESS EXCLUSIVE MODE`)
			check(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			var wg sync.WaitGroup
			defer func() { cancel(); wg.Wait() }()
			schedule, stopRetries := context.WithCancel(ctx)
			defer stopRetries()
			wg.Go(func() { s.RunReload(ctx, 100*time.Millisecond) })
			wg.Go(func() { s.RunRetries(schedule, ctx) })
			var waiter int
			awaitBackground(t, func() bool {
				check(t, s.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT pid FROM pg_locks
 WHERE database=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND relation=$1::text::regclass AND NOT granted),0)`, blocked.table).Scan(&waiter))
				return waiter != 0
			})
			var operation string
			check(t, s.DB.QueryRowContext(ctx, `SELECT split_part(a.query,' ',1)
 FROM pg_locks l JOIN pg_stat_activity a USING(pid)
 WHERE a.pid=$1 AND a.datname=current_database() AND a.state='active'
 AND l.relation=$2::text::regclass AND NOT l.granted`, waiter, blocked.table).Scan(&operation))
			t.Logf("SQL %s waiting on %s, pending id=%s", operation, blocked.table, id)
			if operation != blocked.operation {
				t.Fatal(operation)
			}
			if blocked.table == "request_metering_facts" {
				_, err = s.DB.Exec(`UPDATE api_keys SET status='disabled',updated_at=now()`)
				check(t, err)
				awaitBackground(t, func() bool { return s.Runtime.Current().Authenticate("local-parity-only") == nil })
				t.Log("key revocation published while financial INSERT blocked")
				stopRetries()
				check(t, tx.Rollback())
			}
			awaitBackground(t, func() bool { return s.Ledger.Stats().Pending == 0 })
			var facts, receipts, intents int
			var settled string
			check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_metering_facts),(SELECT count(*) FROM request_settlements),(SELECT count(*) FROM request_intents),request_id FROM request_settlements`).Scan(&facts, &receipts, &intents, &settled))
			t.Logf("SQL facts=%d receipts=%d intents=%d settled id=%s calls=%d", facts, receipts, intents, settled, calls.Load())
			if facts != 1 || receipts != 1 || intents != 0 || settled != id || calls.Load() != 1 {
				t.Fatal("retry lost or duplicated original event")
			}
		})
	}
}

func awaitBackground(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("background task made no progress under lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestShutdownRequestLogs(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	s.Handler()
	defer s.Close()
	s.DB.SetMaxOpenConns(1)
	held, err := s.DB.Conn(t.Context())
	check(t, err)
	defer held.Close()
	entry := requestlog.NewEntry(ledger.Event{ID: uuid.NewString()}, requestlog.Client{})
	before := s.DB.Stats().WaitCount
	s.Logs.TryEnqueue(entry)
	awaitBackground(t, func() bool { return s.DB.Stats().WaitCount > before })
	for range requestlog.Capacity {
		s.Logs.TryEnqueue(entry)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s.Logs.Shutdown(ctx)
	check(t, ctx.Err())
	if s.Logs.TryEnqueue(entry) || s.Logs.Stats() != (requestlog.Stats{Dropped: requestlog.Capacity + 2}) {
		t.Fatal(s.Logs.Stats())
	}
}
