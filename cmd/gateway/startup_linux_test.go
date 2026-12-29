package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/pelletier/go-toml/v2"
)

const uploadHeaders = "POST /v1/responses HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer local-parity-only\r\nContent-Type: application/json\r\n"

func recoveryFixture(t *testing.T, binary string) *processFixture {
	t.Helper()
	f := newProcessFixture(t, binary)
	_, err := f.db.Exec(`INSERT INTO request_intents(id,user_id,api_key_id,started_at,api_operation,client_model)
 SELECT gen_random_uuid(),user_id,id,now(),'responses','client-model' FROM api_keys WHERE name='parity';
 INSERT INTO quota_reset_events(id,credential_id,actor_user_id,requested_at,outcome,windows_reset,correlation_id,benefit_id)
 SELECT gen_random_uuid(),c.id,k.user_id,now(),'redeeming',0,gen_random_uuid(),'quota_reset'
 FROM upstream_credentials c,api_keys k WHERE c.name='parity' AND k.name='parity'`)
	check(t, err)
	return f
}

func (f *processFixture) waitForTable(t *testing.T, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for blocked := false; !blocked; {
		check(t, f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE relation=$1::text::regclass
 AND database=(SELECT oid FROM pg_database WHERE datname=current_database()) AND NOT granted)`, name).Scan(&blocked))
	}
}

func (f *processFixture) recoveryState(t *testing.T, want string, recovered bool) {
	t.Helper()
	var outcome string
	var completed, policy bool
	check(t, f.db.QueryRow(`SELECT outcome,completed_at IS NOT NULL,
 EXISTS(SELECT FROM system_settings WHERE setting_key='forwarding_policy') FROM quota_reset_events`).Scan(&outcome, &completed, &policy))
	t.Logf("SQL reset=%s completed=%t policy=%t calls=%d", outcome, completed, policy, f.calls.Load())
	if outcome != want || completed != recovered || !policy || f.calls.Load() != 0 {
		t.Fatalf("expected reset=%s recovered=%t without upstream calls", want, recovered)
	}
}

func gatewayStartup(t *testing.T, binary string) {
	t.Run("missing_policy", func(t *testing.T) {
		f := newProcessFixture(t, binary)
		db := f.db
		if db == nil {
			var err error
			db, err = store.Open(t.Context(), f.dsn)
			check(t, err)
		}
		_, err := db.Exec(`DELETE FROM system_settings WHERE setting_key='forwarding_policy'`)
		check(t, err)
		if f.db == nil {
			check(t, db.Close())
		}
		f.start(t, loopbackPort(t), "").failedStart(t, "invalid or missing forwarding policy")
		if f.db == nil {
			db, err = store.Open(t.Context(), f.dsn)
			check(t, err)
			defer db.Close()
		}
		var count int
		check(t, db.QueryRow(`SELECT count(*) FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&count))
		if count != 0 || f.calls.Load() != 0 {
			t.Fatal("serve repaired policy or dispatched")
		}
	})
	for _, tc := range []struct {
		name     string
		samePort bool
	}{{"same_port", true}, {"different_port", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProcessFixture(t, binary)
			port := loopbackPort(t)
			p := f.start(t, port, "")
			p.ready(t)
			complete := p.streams(t)
			other, reason := loopbackPort(t), "gateway already running"
			if f.db == nil {
				reason = "cannot open or migrate database"
			}
			if tc.samePort {
				other, reason = port, "address already in use"
			}
			if f.db != nil {
				f.ledger(t, processLedger{Active: 2})
			}
			f.start(t, other, "").failedStart(t, reason)
			if f.db != nil {
				f.ledger(t, processLedger{Active: 2})
			}
			close(f.release)
			complete()
			want := processLedger{Facts: 2, Receipts: 2, Charged: 0.012}
			if f.db != nil {
				f.ledger(t, want)
			}
			p.stop(t)
			f.ledger(t, want)
			if f.calls.Load() != 2 {
				t.Fatal("upstream calls", f.calls.Load())
			}
		})
	}
	if os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") == "" {
		return
	}
	t.Run("lost_session", func(t *testing.T) {
		f := newProcessFixture(t, binary)
		p := f.start(t, loopbackPort(t), "")
		p.ready(t)
		conn, err := net.DialTimeout("tcp", p.addr, time.Second)
		check(t, err)
		defer conn.Close()
		check(t, conn.SetDeadline(time.Now().Add(6*time.Second)))
		body := `{"model":"client-model","input":"hello","stream":true}`
		_, err = fmt.Fprintf(conn, uploadHeaders+"Expect: 100-continue\r\nContent-Length: %d\r\n\r\n", len(body))
		check(t, err)
		line, err := bufio.NewReader(conn).ReadString('\n')
		check(t, err)
		if !strings.Contains(line, "100 Continue") {
			t.Fatal(line)
		}
		var killed bool
		check(t, f.db.QueryRow(`SELECT pg_terminate_backend((SELECT pid FROM pg_locks JOIN pg_stat_activity USING(pid)
 WHERE datname=current_database() AND locktype='advisory' AND objsubid=2 AND granted))`).Scan(&killed))
		if !killed {
			t.Fatal("lock session not terminated")
		}
		start := time.Now()
		for {
			if time.Since(start) > 4*time.Second {
				t.Fatal("listener still open after lock loss")
			}
			c, err := net.DialTimeout("tcp", p.addr, time.Second)
			if err != nil {
				break
			}
			c.Close()
			time.Sleep(10 * time.Millisecond)
		}
		io.WriteString(conn, body)
		conn.Close()
		if p.wait(t) == nil || p.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(p.logs.String(), "gateway lock lost") || f.calls.Load() != 0 {
			t.Fatalf("exit=%v calls=%d %s", p.err, f.calls.Load(), p.logs.String())
		}
		t.Logf("lock loss: %v in %v, upstream calls=%d", p.err, time.Since(start), f.calls.Load())
		f.ledger(t, processLedger{})
	})
	t.Run("crash", func(t *testing.T) {
		f := newProcessFixture(t, binary)
		p := f.start(t, loopbackPort(t), "")
		p.ready(t)
		p.streams(t)
		f.ledger(t, processLedger{Active: 2})
		check(t, p.cmd.Process.Kill())
		if p.wait(t) == nil || p.cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatal("expected crash")
		}
		_, err := f.db.Exec(`UPDATE request_intents SET failed_terminal='{}' WHERE id=(SELECT id FROM request_intents LIMIT 1)`)
		check(t, err)
		p = f.start(t, loopbackPort(t), "")
		p.ready(t)
		f.ledger(t, processLedger{Orphaned: 1, Reconcile: 1})
		close(f.release)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		tail, err := io.ReadAll(p.sse(t, ctx))
		check(t, err)
		if !strings.Contains(string(tail), "response.completed") {
			t.Fatal(string(tail))
		}
		f.ledger(t, processLedger{Orphaned: 1, Reconcile: 1, Facts: 1, Receipts: 1, Charged: 0.006})
		p.stop(t)
		if strings.Count(p.logs.String(), "accounting_reconciliation_required") != 2 || f.calls.Load() != 3 {
			t.Fatalf("calls=%d %s", f.calls.Load(), p.logs.String())
		}
	})
	t.Run("identity_wait", func(t *testing.T) {
		f := recoveryFixture(t, binary)
		tx, err := f.db.Begin()
		check(t, err)
		defer tx.Rollback()
		_, err = tx.Exec(`LOCK public._gateway_database_identity IN ACCESS EXCLUSIVE MODE`)
		check(t, err)
		p := f.start(t, loopbackPort(t), "")
		f.waitForTable(t, "public._gateway_database_identity")
		f.recoveryState(t, "redeeming", false)
		check(t, p.cmd.Process.Signal(syscall.SIGTERM))
		p.failedStart(t, "cannot open or migrate database")
		check(t, tx.Rollback())
		f.recoveryState(t, "redeeming", false)
		f.ledger(t, processLedger{Active: 1})
		p = f.start(t, loopbackPort(t), "")
		p.ready(t)
		f.recoveryState(t, "unknown", true)
		f.ledger(t, processLedger{Orphaned: 1})
		p.stop(t)
	})
	t.Run("missing_identity", func(t *testing.T) {
		f := recoveryFixture(t, binary)
		_, err := f.db.Exec(`DELETE FROM public._gateway_database_identity`)
		check(t, err)
		f.start(t, loopbackPort(t), "").failedStart(t, store.ErrHistory.Error())
		f.recoveryState(t, "redeeming", false)
		f.ledger(t, processLedger{Active: 1})
	})
	t.Run("changed_identity", func(t *testing.T) {
		f := recoveryFixture(t, binary)
		tx, err := f.db.Begin()
		check(t, err)
		defer tx.Rollback()
		_, err = tx.Exec(`LOCK system_settings IN ACCESS EXCLUSIVE MODE`)
		check(t, err)
		p := f.start(t, loopbackPort(t), "")
		f.waitForTable(t, "system_settings")
		_, err = tx.Exec(`UPDATE public._gateway_database_identity SET database_id=gen_random_uuid()`)
		check(t, err)
		check(t, tx.Commit())
		p.failedStart(t, "ledger database identity changed")
		f.ledger(t, processLedger{Active: 1})
	})
	t.Run("before_recovery", func(t *testing.T) {
		f := recoveryFixture(t, binary)
		busy, err := net.Listen("tcp4", "127.0.0.1:0")
		check(t, err)
		defer busy.Close()
		port := loopbackPort(t)
		auth, err := toml.Marshal(testutil.AuthConfig(t))
		check(t, err)
		console := func(port int) string {
			return fmt.Sprintf("[console]\nenabled=true\nhost='127.0.0.1'\nport=%d\n[auth]\n", port)
		}
		f.start(t, port, console(busy.Addr().(*net.TCPAddr).Port)+string(auth)).failedStart(t, "address already in use")
		f.ledger(t, processLedger{Active: 1})
		f.start(t, port, console(loopbackPort(t))).failedStart(t, "invalid console auth configuration")
		f.ledger(t, processLedger{Active: 1})
		tx, err := f.db.Begin()
		check(t, err)
		defer tx.Rollback()
		_, err = tx.Exec(`LOCK TABLE request_intents IN ACCESS EXCLUSIVE MODE`)
		check(t, err)
		p := f.start(t, port, "")
		f.waitForTable(t, "request_intents")
		check(t, p.cmd.Process.Signal(syscall.SIGTERM))
		p.failedStart(t, "cannot verify billing database or recover request intents")
		check(t, tx.Rollback())
		f.ledger(t, processLedger{Active: 1})
		if f.calls.Load() != 0 {
			t.Fatal("upstream calls before ready", f.calls.Load())
		}
		p = f.start(t, port, console(loopbackPort(t))+string(auth))
		p.ready(t)
		f.ledger(t, processLedger{Orphaned: 1})
		p.stop(t)
	})
}
