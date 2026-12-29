package main

import (
	"bufio"
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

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

func gatewaySettlementShutdown(t *testing.T, binary string) {
	if os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	locked := func(t *testing.T, extra string) (*processFixture, *gatewayProcess, string, func()) {
		t.Helper()
		f := newProcessFixture(t, binary)
		f.grace = 1
		p := f.start(t, loopbackPort(t), extra)
		p.ready(t)
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		t.Cleanup(cancel)
		r := p.sse(t, ctx)
		var id string
		check(t, f.db.QueryRow(`SELECT id FROM request_intents`).Scan(&id))
		tx, err := f.db.Begin()
		check(t, err)
		t.Cleanup(func() { tx.Rollback() })
		_, err = tx.Exec(`LOCK TABLE request_metering_facts IN SHARE MODE`)
		check(t, err)
		close(f.release)
		for {
			line, err := r.ReadString('\n')
			check(t, err)
			if strings.Contains(line, "response.completed") {
				break
			}
		}
		awaitBackground(t, func() bool {
			var waiting bool
			check(t, f.db.QueryRow(`SELECT EXISTS(SELECT FROM pg_locks l JOIN pg_stat_activity a USING(pid)
 WHERE a.datname=current_database() AND l.relation='request_metering_facts'::regclass AND NOT l.granted AND a.query LIKE 'INSERT INTO request_metering_facts%')`).Scan(&waiting))
			return waiting
		})
		t.Logf("client completed, SQL INSERT waiting, id=%s", id)
		return f, p, id, func() { check(t, tx.Rollback()) }
	}
	t.Run("first_persist", func(t *testing.T) {
		f, p, id, unlock := locked(t, "")
		start := time.Now()
		check(t, p.cmd.Process.Signal(syscall.SIGTERM))
		time.Sleep(1800 * time.Millisecond)
		check(t, p.cmd.Process.Signal(syscall.SIGINT))
		unlock()
		check(t, p.wait(t))
		t.Log(time.Since(start), p.logs.String())
		f.ledger(t, processLedger{Facts: 1, Receipts: 1, Charged: 0.006})
		var settled string
		check(t, f.db.QueryRow(`SELECT id FROM request_metering_facts WHERE outcome='succeeded' AND upstream_outcome='completed' AND delivery_outcome='delivered' AND usage_state='final'`).Scan(&settled))
		if settled != id || f.calls.Load() != 1 || strings.Count(p.logs.String(), "gateway draining") != 1 || !strings.Contains(p.logs.String(), "forced=0") {
			t.Fatal(settled, f.calls.Load(), p.logs.String())
		}
	})
	t.Run("deadline", func(t *testing.T) {
		f, p, id, unlock := locked(t, "[request_logging]\nshutdown_drain_seconds=1\n[observability]\nfilter='off'")
		start := time.Now()
		check(t, p.cmd.Process.Signal(syscall.SIGTERM))
		err := p.wait(t)
		elapsed := time.Since(start)
		unlock()
		t.Log(elapsed, p.logs.String())
		if err == nil || p.cmd.ProcessState.ExitCode() != 1 || elapsed < 2*time.Second || elapsed > 3500*time.Millisecond ||
			!strings.Contains(p.logs.String(), "first_ids=["+id+"]") || !strings.Contains(p.logs.String(), "unfinished=1") || strings.Contains(p.logs.String(), "gateway ready") {
			t.Error("missing or incorrect deadline failure")
		}
		f.ledger(t, processLedger{Active: 1})
		next := f.start(t, loopbackPort(t), "")
		next.ready(t)
		next.stop(t)
		f.ledger(t, processLedger{Orphaned: 1})
		if f.calls.Load() != 1 || !strings.Contains(next.logs.String(), id) {
			t.Fatal(f.calls.Load(), next.logs.String())
		}
	})
	t.Run("stalled_stderr", func(t *testing.T) {
		f := newProcessFixture(t, binary)
		f.grace = 1
		r, w, err := os.Pipe()
		check(t, err)
		defer r.Close()
		defer w.Close()
		p := f.startWithStderr(t, loopbackPort(t), "[request_logging]\nshutdown_drain_seconds=1", w)
		p.ready(t)
		check(t, r.SetReadDeadline(time.Now().Add(3*time.Second)))
		reader := bufio.NewReader(r)
		for {
			line, err := reader.ReadString('\n')
			check(t, err)
			if strings.Contains(line, "gateway ready") {
				break
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		p.sse(t, ctx)
		size, err := unix.FcntlInt(w.Fd(), unix.F_GETPIPE_SZ, 0)
		check(t, err)
		_, err = w.Write(make([]byte, size))
		check(t, err)
		start := time.Now()
		check(t, p.cmd.Process.Signal(syscall.SIGTERM))
		select {
		case <-p.done:
			check(t, p.err)
		case <-time.After(2500 * time.Millisecond):
			t.Fatal("shutdown blocked by unread stderr")
		}
		t.Log("exit with full pipe", time.Since(start))
		f.ledger(t, processLedger{Facts: 1, Receipts: 1})
		awaitBackground(t, func() bool {
			var locks int
			check(t, f.db.QueryRow(`SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING(pid)
 WHERE a.datname=current_database() AND locktype='advisory' AND objsubid=2 AND granted`).Scan(&locks))
			return locks == 0
		})
		if f.calls.Load() != 1 {
			t.Fatal(f.calls.Load())
		}
	})
	t.Run("last_finish", func(t *testing.T) {
		f := newProcessFixture(t, binary)
		f.grace = 1
		p := f.start(t, loopbackPort(t), "")
		p.ready(t)
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		p.sse(t, ctx)
		var id string
		check(t, f.db.QueryRow(`SELECT id FROM request_intents`).Scan(&id))
		_, err := f.db.Exec(`CREATE SEQUENCE attempts; CREATE FUNCTION fail_first() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN
 IF nextval('attempts')=1 THEN RAISE EXCEPTION 'first finish'; END IF; RETURN OLD; END;$$;
 CREATE TRIGGER pause BEFORE DELETE ON request_intents FOR EACH ROW EXECUTE FUNCTION fail_first()`)
		check(t, err)
		start := time.Now()
		p.stop(t)
		t.Log(time.Since(start), p.logs.String())
		f.ledger(t, processLedger{Facts: 1, Receipts: 1})
		var attempts int
		var settled string
		check(t, f.db.QueryRow(`SELECT last_value,id FROM attempts,request_metering_facts WHERE outcome='cancelled'`).Scan(&attempts, &settled))
		if attempts != 2 || id != settled || f.calls.Load() != 1 || time.Since(start) < 2*time.Second || !strings.Contains(p.logs.String(), "forced=1") {
			t.Fatal(attempts, settled, f.calls.Load())
		}
	})
}
