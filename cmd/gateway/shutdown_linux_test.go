package main

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func gatewayGrace(t *testing.T, binary string) {
	f := newProcessFixture(t, binary)
	p := f.start(t, loopbackPort(t), "")
	p.ready(t)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	idle := p.dial(t, ctx)
	complete := p.streams(t)
	start := time.Now()
	check(t, p.cmd.Process.Signal(syscall.SIGTERM))
	time.Sleep(350 * time.Millisecond)
	close(f.release)
	_, _, err := idle.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Errorf("idle WS: %v", err)
	}
	complete()
	check(t, p.wait(t))
	t.Logf("idle %v; exit after %s", err, time.Since(start))
	if n := f.calls.Load(); n != 2 {
		t.Fatalf("upstream calls=%d", n)
	}
	f.ledger(t, processLedger{Facts: 2, Receipts: 2, Charged: 0.012})
	f.outcomes(t, "succeeded/completed/delivered/final")
}

func gatewayForce(t *testing.T, binary string) {
	f := newProcessFixture(t, binary)
	f.grace = 1
	p := f.start(t, loopbackPort(t), "")
	p.ready(t)
	p.streams(t)
	start := time.Now()
	check(t, p.cmd.Process.Signal(syscall.SIGINT))
	check(t, p.wait(t))
	elapsed := time.Since(start)
	close(f.release)
	t.Logf("forced after %s calls=%d", elapsed, f.calls.Load())
	if elapsed < time.Second || elapsed > 4*time.Second || f.calls.Load() != 2 || !strings.Contains(p.logs.String(), "gateway request grace expired") {
		t.Fatal("wrong grace or dispatch count")
	}
	f.ledger(t, processLedger{Facts: 2, Receipts: 2})
	f.outcomes(t, "cancelled/incomplete/disconnected/missing")
}

func (f *processFixture) outcomes(t *testing.T, want string) {
	t.Helper()
	db := f.db
	if db == nil {
		var err error
		db, err = store.Open(t.Context(), f.dsn)
		check(t, err)
		defer db.Close()
	}
	var n int
	check(t, db.QueryRow(`SELECT count(DISTINCT request_protocol) FROM request_metering_facts WHERE outcome||'/'||upstream_outcome||'/'||delivery_outcome||'/'||usage_state=$1`, want).Scan(&n))
	t.Logf("SQL %s protocols=%d", want, n)
	if n != 2 {
		t.Fatal(n)
	}
}
