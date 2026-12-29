package relay_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/stdlib"
	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

type recoveryCalls struct{ primary, backup atomic.Int32 }

func (c *recoveryCalls) total() int32 { return c.primary.Load() + c.backup.Load() }

func recoveryFixture(t *testing.T) (*relay.Service, string, *recoveryCalls) {
	t.Helper()
	t.Setenv("GATEWAY_TEST_TRANSPORT_SOCKET", "")
	up := new(recoveryCalls)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		switch in.Model {
		case "upstream-alias":
			up.primary.Add(1)
		case "backup":
			up.backup.Add(1)
		default:
			t.Errorf("unexpected upstream model %q", in.Model)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	t.Cleanup(mock.Close)
	db, dsn := testutil.ParityDB(t, mock.URL, "responses-ws")
	s := &relay.Service{Runtime: new(routing.Runtime), DB: db, SQLite: strings.HasPrefix(dsn, "sqlite:")}
	retryBackup(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET lock_session=TRUE,updated_at=ag_now() WHERE name='parity';
 UPDATE model_capability_candidates SET upstream_model='backup' WHERE capability_id=(SELECT id FROM upstream_channels WHERE name='1')`)
	return s, dsn, up
}

func recoveryRequest() *http.Request {
	r := inputRequest(strings.NewReader(`{"model":"client-model","input":"hi"}`))
	r.Header.Set("Session-Id", "recovery")
	return r
}

func reopenRecoveryDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), dsn)
	check(t, err)
	t.Cleanup(func() { check(t, db.Close()) })
	return db
}

func checkFirstLock(t *testing.T, db *sql.DB) {
	t.Helper()
	var rows, revision int
	var name string
	var locked bool
	check(t, db.QueryRow(`SELECT count(*) OVER (),c.name,b.locked,b.revision
 FROM session_channel_bindings b JOIN upstream_channels c ON c.id=b.channel_id`).Scan(&rows, &name, &locked, &revision))
	t.Logf("bindings=%d channel=%s locked=%t revision=%d", rows, name, locked, revision)
	if rows != 1 || name != "parity" || !locked || revision != 1 {
		t.Fatal("first dispatch lock missing or changed")
	}
}

func checkRecoveryRoute(t *testing.T, s *relay.Service, h http.Handler, up *recoveryCalls) {
	t.Helper()
	publishChange(t, s, `UPDATE upstream_channels SET enabled=FALSE,lock_session=FALSE,updated_at=ag_now() WHERE name='parity'`)
	w := inputPost(h, recoveryRequest())
	check(t, s.Drain(t.Context()))
	t.Logf("same session after disabling parity: status=%d primary=%d backup=%d", w.Code, up.primary.Load(), up.backup.Load())
	if w.Code != 409 || !strings.Contains(w.Body.String(), "session_channel_unavailable") || up.total() != 0 {
		t.Fatal(w.Body)
	}
	w = postPermit(h)
	check(t, s.Drain(t.Context()))
	t.Logf("independent request: status=%d primary=%d backup=%d", w.Code, up.primary.Load(), up.backup.Load())
	if w.Code != 200 || up.primary.Load() != 0 || up.backup.Load() != 1 {
		t.Fatal(w.Body)
	}
	checkFirstLock(t, s.DB)
}

type bindingCommitConn struct {
	net.Conn
	binding bool
	commit  atomic.Bool
	dropped *atomic.Bool
}

func (c *bindingCommitConn) Write(b []byte) (int, error) {
	if bytes.Contains(bytes.ToLower(b), []byte("insert into session_channel_bindings")) {
		c.binding = true
	}
	if c.binding && bytes.HasSuffix(b, []byte("commit\x00")) {
		c.commit.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *bindingCommitConn) Read(b []byte) (int, error) {
	if !c.commit.Load() {
		return c.Conn.Read(b)
	}
	// Consume the server's actual CommandComplete before pgx sees it.
	msg, err := pgproto3.NewFrontend(c.Conn, io.Discard).Receive()
	if done, ok := msg.(*pgproto3.CommandComplete); err == nil && ok && string(done.CommandTag) == "COMMIT" {
		c.dropped.Store(true)
	}
	c.Conn.Close()
	return c.Conn.Read(b)
}

func loseBindingCommit(t *testing.T, s *relay.Service, dsn string, dropped *atomic.Bool) {
	t.Helper()
	if s.SQLite {
		conn, err := s.DB.Conn(t.Context())
		check(t, err)
		defer conn.Close()
		check(t, conn.Raw(func(v any) error {
			db := v.(driver.Conn).Raw()
			var binding bool
			db.UpdateHook(func(_ sqlite3.AuthorizerActionCode, _, table string, _ int64) {
				binding = binding || table == "session_channel_bindings"
			})
			db.WALHook(func(*sqlite3.Conn, string, int) error {
				if binding && dropped.CompareAndSwap(false, true) {
					return sqlite3.IOERR
				}
				return nil
			})
			return nil
		}))
		return
	}
	cfg, err := pgx.ParseConfig(dsn)
	check(t, err)
	dial := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &bindingCommitConn{Conn: conn, dropped: dropped}, nil
	}
	s.DB = stdlib.OpenDB(*cfg)
	t.Cleanup(func() { check(t, s.DB.Close()) })
}

func TestSessionLostCommitReply(t *testing.T) {
	s, dsn, up := recoveryFixture(t)
	var dropped atomic.Bool
	loseBindingCommit(t, s, dsn, &dropped)
	b := admissionBarrier{slog.DiscardHandler, make(chan struct{}), make(chan struct{})}
	s.ProxyLog = slog.New(&pauseOnce{admissionBarrier: b})
	h := s.Handler()
	defer s.Close()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- inputPost(h, recoveryRequest()) }()
	select {
	case <-b.admitted:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	}
	var id string
	err := s.DB.QueryRow(`SELECT id FROM request_intents`).Scan(&id)
	close(b.resume)
	check(t, err)
	w := <-done
	check(t, s.Drain(t.Context()))
	t.Logf("dropped=%t status=%d calls=%d", dropped.Load(), w.Code, up.total())
	if !dropped.Load() || w.Code != 503 || !strings.Contains(w.Body.String(), "session_routing_unavailable") || up.total() != 0 {
		t.Fatal(w.Body)
	}
	var intents, receipts int
	check(t, s.DB.QueryRow(`SELECT (SELECT count(*) FROM request_intents),count(*)
 FROM request_metering_facts f JOIN request_settlements s ON s.request_id=f.id
 WHERE f.id=$1 AND f.upstream_outcome='not_started' AND CAST(s.cost_amount AS REAL)=0`, id).Scan(&intents, &receipts))
	t.Logf("original=%s intents=%d not_started zero receipts=%d", id, intents, receipts)
	if intents != 0 || receipts != 1 {
		t.Fatal("original intent not retired exactly once")
	}
	checkFirstLock(t, s.DB)
	checkRecoveryRoute(t, s, h, up)
	check(t, s.DB.Close())
	checkFirstLock(t, reopenRecoveryDB(t, dsn))
}

func TestSessionCrashAfterCommit(t *testing.T) {
	const child = "GATEWAY_TEST_SESSION_CRASH_DSN"
	const dialExit = 86
	if dsn := os.Getenv(child); dsn != "" {
		syscall.Umask(0077)
		db, err := store.Open(t.Context(), dsn)
		check(t, err)
		s := &relay.Service{Runtime: new(routing.Runtime), DB: db, SQLite: strings.HasPrefix(dsn, "sqlite:")}
		check(t, s.Ledger.Start(t.Context(), db, s.SQLite))
		check(t, s.Reload(t.Context()))
		var base string
		check(t, db.QueryRow(`SELECT base_url FROM upstream_accesses`).Scan(&base))
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{ConnectStart: func(_, addr string) {
			if "http://"+addr == base {
				os.Exit(dialExit)
			}
		}})
		w := inputPost(s.Handler(), recoveryRequest().WithContext(ctx))
		t.Fatal("missed upstream dial", w.Code, w.Body)
	}
	s, dsn, up := recoveryFixture(t)
	check(t, s.DB.Close())
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSessionCrashAfterCommit$")
	cmd.Env = append(os.Environ(), child+"="+dsn)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != dialExit {
		t.Fatalf("expected exit before upstream dial: %v %s", err, out)
	}
	db := reopenRecoveryDB(t, dsn)
	var id string
	check(t, db.QueryRow(`SELECT id FROM request_intents WHERE failure_code IS NULL AND failed_terminal IS NULL`).Scan(&id))
	t.Logf("exit=%d original=%s calls=%d", exit.ExitCode(), id, up.total())
	checkFirstLock(t, db)
	restarted := &relay.Service{Runtime: new(routing.Runtime), DB: db, SQLite: s.SQLite}
	check(t, restarted.Ledger.VerifyIdentity(t.Context(), db, s.SQLite))
	check(t, restarted.Ledger.Start(t.Context(), db, s.SQLite))
	check(t, restarted.Reload(t.Context()))
	h := restarted.Handler()
	defer restarted.Close()
	checkRecoveryRoute(t, restarted, h, up)
	var orphaned, facts, receipts int
	check(t, db.QueryRow(`SELECT count(*),(SELECT count(*) FROM request_metering_facts WHERE id=$1),
 (SELECT count(*) FROM request_settlements WHERE request_id=$1) FROM request_intents
 WHERE id=$1 AND failure_code='orphaned' AND failed_terminal IS NULL`, id).Scan(&orphaned, &facts, &receipts))
	t.Logf("original=%s orphaned=%d facts=%d receipts=%d", id, orphaned, facts, receipts)
	if orphaned != 1 || facts != 0 || receipts != 0 {
		t.Fatal("orphan was replayed or lost")
	}
}
