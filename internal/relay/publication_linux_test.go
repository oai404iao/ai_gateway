package relay_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func publicationService(t *testing.T, base string) *relay.Service {
	t.Helper()
	return publicationOperation(t, base, "responses-ws")
}

func publicationOperation(t *testing.T, base, operation string) *relay.Service {
	t.Helper()
	db, raw := testutil.ParityDB(t, base, operation)
	s := &relay.Service{CancelDrainTimeout: 2 * time.Second, DB: db, SQLite: strings.HasPrefix(raw, "sqlite:"), Runtime: &routing.Runtime{}, TransportSocket: os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")}
	check(t, s.Runtime.Reload(t.Context(), db, s.SQLite))
	return s
}

func publishChange(t *testing.T, s *relay.Service, update string) {
	t.Helper()
	ctx := routing.WithRuntime(t.Context(), s.Runtime)
	commitChange(t, ctx, s, update)
	check(t, s.Reload(ctx))
}

func commitChange(t *testing.T, ctx context.Context, s *relay.Service, update string) {
	t.Helper()
	if !s.SQLite {
		update = strings.ReplaceAll(update, "'[]'", "ARRAY[]::uuid[]")
		update = strings.ReplaceAll(update, "ag_now()", "now()")
	}
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(update)
	check(t, err)
	check(t, routing.Commit(ctx, tx))
}

func TestPermitOldBuildAndCancelledPublisher(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	h := s.Handler()
	defer s.Close()
	rt := s.Runtime
	original := rt.Current()
	ready, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	rt.SetReconciler(func(snap *routing.Snapshot) {
		if snap != original && paused.CompareAndSwap(false, true) {
			close(ready)
			<-release
		}
	})
	done := make(chan error, 1)
	go func() { done <- rt.Reload(t.Context(), s.DB, s.SQLite) }()
	select {
	case err := <-done:
		t.Fatalf("did not pause: %v", err)
	case <-ready:
	}
	ctx, cancel := context.WithCancel(routing.WithRuntime(t.Context(), rt))
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	now := "now()"
	if s.SQLite {
		now = "ag_now()"
	}
	_, err = tx.Exec(`UPDATE api_keys SET status='disabled',updated_at=` + now)
	check(t, err)
	check(t, routing.Commit(ctx, tx))
	cancel()
	overlapping := rt.BeginChange()
	close(release)
	if !errors.Is(<-done, routing.ErrPending) {
		t.Fatal("stale publication accepted")
	}
	if rt.View() != nil || rt.Current() != original {
		t.Fatal("stale view reopened")
	}
	for _, path := range []string{"/v1/models", "/v1/responses"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer local-parity-only")
		h.ServeHTTP(w, req)
		if w.Code != 503 || !strings.Contains(w.Body.String(), "configuration_unavailable") {
			t.Fatalf("%s %d %s", path, w.Code, w.Body.String())
		}
	}
	overlapping(routing.Committed)
	check(t, s.Reload(ctx))
	p := rt.Status()
	if !p.Available || p.Applied != p.Revision || p.Revision != 2 || rt.View().Authenticate("local-parity-only") != nil {
		t.Fatalf("cancelled publisher: %+v", p)
	}
}
func setPrice(t *testing.T, s *relay.Service, price string) {
	t.Helper()
	now := "now()"
	if s.SQLite {
		now = "ag_now()"
	}
	ctx := routing.WithRuntime(t.Context(), s.Runtime)
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE models SET input_unit_price=$1,updated_at=`+now, price)
	check(t, err)
	check(t, routing.CommitPrice(ctx, tx))
	if s.Runtime.View() == nil || !s.Runtime.Status().PricePending {
		t.Fatal("price-only commit closed authorization or lost pending state")
	}
	check(t, s.Reload(ctx))
}

func TestPermitCancelledWrites(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"commit", "price", "exec"} {
		t.Run(mode, func(t *testing.T) {
			s := publicationService(t, "http://127.0.0.1:1")
			h := s.Handler()
			defer s.Close()
			header := http.Header{}
			ctx, cancel := context.WithCancel(routing.WithOutcome(routing.WithRuntime(t.Context(), s.Runtime), header))
			defer cancel()
			routing.Writing(ctx)
			now := "now()"
			if s.SQLite {
				now = "ag_now()"
			}
			update := `UPDATE api_keys SET status='disabled',updated_at=` + now
			var err error
			switch mode {
			case "commit", "price":
				if mode == "price" {
					update = `UPDATE models SET input_unit_price=999,updated_at=` + now
				}
				tx, e := routing.BeginWrite(ctx, s.DB, nil)
				check(t, e)
				defer tx.Rollback()
				_, e = tx.Exec(update)
				check(t, e)
				cancel()
				if mode == "price" {
					err = routing.CommitPrice(ctx, tx)
				} else {
					err = routing.Commit(ctx, tx)
				}
			case "exec":
				cancel()
				_, err = routing.ExecChange(ctx, s.DB, s.SQLite, update)
			}
			var status string
			check(t, s.DB.QueryRow(`SELECT status FROM api_keys`).Scan(&status))
			var changed bool
			check(t, s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM models WHERE CAST(input_unit_price AS NUMERIC)=999)`).Scan(&changed))
			if changed || s.Runtime.Status().PricePending {
				t.Error("cancelled price was committed")
			}
			if !errors.Is(err, context.Canceled) || errors.Is(err, routing.ErrUnknown) || status != "active" || header.Get("X-Configuration-Outcome") != "not_committed" {
				t.Errorf("write: %v key=%s header=%v", err, status, header)
			}
			if e := s.Reload(t.Context()); e != nil {
				t.Errorf("reload: %v", e)
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/v1/models", nil)
			req.Header.Set("Authorization", "Bearer local-parity-only")
			h.ServeHTTP(w, req)
			if p := s.Runtime.Status(); p.Revision != 0 || !p.Available || w.Code != 200 {
				t.Fatalf("models=%d publication=%+v", w.Code, p)
			}
		})
	}
}

func TestPermitSerializationFailure(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	if s.SQLite {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := routing.WithRuntime(t.Context(), s.Runtime)
	opts := &sql.TxOptions{Isolation: sql.LevelSerializable}
	a, err := routing.BeginWrite(ctx, s.DB, opts)
	check(t, err)
	defer a.Rollback()
	h := http.Header{}
	other := routing.WithOutcome(ctx, h)
	routing.Writing(other)
	b, err := routing.BeginWrite(other, s.DB, opts)
	check(t, err)
	defer b.Rollback()
	var n int
	check(t, a.QueryRow(`SELECT count(*) FROM api_keys WHERE status='active'`).Scan(&n))
	check(t, b.QueryRow(`SELECT count(*) FROM users WHERE status='active'`).Scan(&n))
	_, err = a.Exec(`UPDATE users SET display_name='renamed' WHERE email='parity@example.test'`)
	check(t, err)
	_, err = b.Exec(`UPDATE api_keys SET status='disabled'`)
	check(t, err)
	check(t, routing.Commit(ctx, a))
	err = routing.Commit(other, b)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
		t.Fatalf("expected serialization failure at commit: %v", err)
	}
	checkRejected(t, s, h, err, 1)
}

func TestPermitDeferredForeignKey(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	_, err := s.DB.Exec(`CREATE TABLE test_parent (id INTEGER PRIMARY KEY); CREATE TABLE test_child(id INTEGER REFERENCES test_parent(id) DEFERRABLE INITIALLY DEFERRED)`)
	check(t, err)
	h := http.Header{}
	ctx := routing.WithOutcome(routing.WithRuntime(t.Context(), s.Runtime), h)
	routing.Writing(ctx)
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO test_child VALUES(1)`)
	check(t, err)
	err = routing.Commit(ctx, tx)
	var n int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM test_child`).Scan(&n))
	if err == nil || n != 0 {
		t.Fatalf("deferred constraint: rows=%d err=%v", n, err)
	}
	checkRejected(t, s, h, err, 0)
}

func TestPermitAbortedTransaction(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	if s.SQLite {
		t.Skip("requires disposable PostgreSQL")
	}
	h := http.Header{}
	ctx := routing.WithOutcome(routing.WithRuntime(t.Context(), s.Runtime), h)
	routing.Writing(ctx)
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(tx.SQL, `UPDATE api_keys SET status='disabled'`)
	check(t, err)
	if _, err = tx.ExecContext(tx.SQL, `SELECT 1/0`); err == nil {
		t.Fatal("expected transaction abort")
	}
	err = routing.Commit(ctx, tx)
	if !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("COMMIT returned %v", err)
	}
	checkRejected(t, s, h, err, 0)
}

func TestPermitIdleTransactionExpired(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	if s.SQLite {
		t.Skip("requires disposable PostgreSQL")
	}
	h := http.Header{}
	ctx := routing.WithOutcome(routing.WithRuntime(t.Context(), s.Runtime), h)
	routing.Writing(ctx)
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	var pid int
	check(t, tx.QueryRowContext(tx.SQL, `SELECT pg_backend_pid()`).Scan(&pid))
	_, err = tx.ExecContext(tx.SQL, `SET LOCAL idle_in_transaction_session_timeout='150ms'; UPDATE api_keys SET status='disabled'`)
	check(t, err)
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for alive := true; alive; {
		check(t, s.DB.QueryRowContext(probe, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE pid=$1)`, pid).Scan(&alive))
	}
	err = routing.Commit(tx.SQL, tx)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "25P03" {
		t.Fatalf("expected idle transaction timeout: %v", err)
	}
	checkRejected(t, s, h, err, 0)
}

func TestPermitDeferredLockTimeout(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	if s.SQLite {
		t.Skip("requires disposable PostgreSQL")
	}
	_, err := s.DB.Exec(`CREATE FUNCTION wait_for_lock() RETURNS trigger AS $$
 BEGIN PERFORM pg_advisory_xact_lock(768); RETURN NEW; END $$ LANGUAGE plpgsql;
 CREATE CONSTRAINT TRIGGER before_commit AFTER UPDATE ON api_keys DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW EXECUTE FUNCTION wait_for_lock()`)
	check(t, err)
	other, err := s.DB.BeginTx(t.Context(), nil)
	check(t, err)
	defer other.Rollback()
	_, err = other.Exec(`SELECT pg_advisory_xact_lock(768)`)
	check(t, err)
	h := http.Header{}
	ctx := routing.WithOutcome(routing.WithRuntime(t.Context(), s.Runtime), h)
	routing.Writing(ctx)
	tx, err := routing.BeginWrite(ctx, s.DB, nil)
	check(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(tx.SQL, `SET LOCAL lock_timeout='100ms'; UPDATE api_keys SET status='disabled'`)
	check(t, err)
	err = routing.Commit(tx.SQL, tx)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "55P03" {
		t.Fatalf("expected lock timeout in deferred trigger: %v", err)
	}
	checkRejected(t, s, h, err, 0)
}

type lostCommitAck struct {
	net.Conn
	armed  *atomic.Bool
	cancel context.CancelFunc
}

func (c lostCommitAck) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.armed.CompareAndSwap(true, false) {
		c.cancel()
		return 0, io.EOF
	}
	return n, err
}

func TestPermitLostCommitAck(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	if s.SQLite {
		t.Skip("requires disposable PostgreSQL")
	}
	handler := s.Handler()
	defer s.Close()
	h := http.Header{}
	ctx, cancel := context.WithCancel(routing.WithOutcome(routing.WithRuntime(t.Context(), s.Runtime), h))
	defer cancel()
	routing.Writing(ctx)
	cfg, err := pgx.ParseConfig(os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES"))
	check(t, err)
	check(t, s.DB.QueryRow(`SELECT current_database()`).Scan(&cfg.Database))
	dial := cfg.DialFunc
	var armed atomic.Bool
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return lostCommitAck{c, &armed, cancel}, nil
	}
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	tx, err := routing.BeginWrite(ctx, db, nil)
	check(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(tx.SQL, `UPDATE api_keys SET status='disabled'`)
	check(t, err)
	armed.Store(true)
	err = routing.Commit(tx.SQL, tx)
	var key string
	check(t, s.DB.QueryRow(`SELECT status FROM api_keys`).Scan(&key))
	p := s.Runtime.Status()
	if armed.Load() || ctx.Err() == nil || key != "disabled" || !errors.Is(err, routing.ErrUnknown) || h.Get("X-Configuration-Outcome") != "unknown" || !p.Unknown || p.Revision != 1 || p.Applied != 0 || p.Changing != 0 || p.Available {
		t.Fatalf("lost ACK: %v header=%v key=%s state=%+v", err, h, key, p)
	}
	for range 2 {
		if !errors.Is(s.Reload(t.Context()), routing.ErrUnknown) {
			t.Fatal("reload cleared unknown")
		}
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	handler.ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatalf("models=%d", w.Code)
	}
}

func checkRejected(t *testing.T, s *relay.Service, h http.Header, err error, revision uint64) {
	t.Helper()
	var key string
	check(t, s.DB.QueryRow(`SELECT status FROM api_keys`).Scan(&key))
	p := s.Runtime.Status()
	if errors.Is(err, routing.ErrUnknown) || h.Get("X-Configuration-Outcome") != "not_committed" || key != "active" || p.Unknown || p.Changing != 0 || p.Revision != revision || p.Applied != 0 || p.Available != (revision == 0) {
		t.Fatalf("rejection: %v header=%v key=%s state=%+v", err, h, key, p)
	}
	handler := s.Handler()
	defer s.Close()
	check(t, s.Reload(t.Context()))
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	handler.ServeHTTP(w, req)
	if p = s.Runtime.Status(); w.Code != 200 || !p.Available || p.Applied != revision {
		t.Fatalf("models=%d state=%+v", w.Code, p)
	}
}
