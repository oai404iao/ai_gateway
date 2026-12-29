package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

type loseCommitReply struct {
	net.Conn
	armed *atomic.Bool
}

func (c loseCommitReply) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if bytes.Contains(b[:n], []byte("COMMIT\x00")) && c.armed.CompareAndSwap(true, false) {
		c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func loseCommitDB(t *testing.T, url string, armed *atomic.Bool) *sql.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(url)
	faultCheck(t, err)
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := new(net.Dialer).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return loseCommitReply{conn, armed}, nil
	}
	lossy := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { lossy.Close() })
	return lossy
}

func TestPostgresLostCommitReply(t *testing.T) {
	t.Parallel()
	url := testutil.PostgresDSN(t)
	db := openCrashFixture(t, url)
	ctx := t.Context()
	e := seedTerminal(t, db)
	admit(t, db, false, &e)
	var armed atomic.Bool
	lossy := loseCommitDB(t, url, &armed)
	var p Pipeline
	armed.Store(true)
	if err := p.Finish(ctx, lossy, false, e); !errors.Is(err, errCommitUnknown) || armed.Load() || p.Stats().Pending != 1 {
		t.Fatal(err, p.Stats())
	}
	conflict := e
	conflict.ResponseModel = "other"
	faultCheck(t, conflict.Meter())
	if err := p.Finish(ctx, db, false, conflict); !errors.Is(err, ErrConflict) || p.Stats().Settled != 0 {
		t.Fatal(err, p.Stats())
	}
	faultCheck(t, p.retryDue(ctx, db, false, time.Now().Add(time.Second)))
	faultCheck(t, p.Finish(ctx, db, false, e))
	if s := p.Stats(); s.Settled != 1 || s.Committed != 1 || s.Pending != 0 || !s.Available {
		t.Fatal(s)
	}
	checkReplay(t, db, false, ledgerState{facts: 1, receipts: 1})
}

func TestAdmissionLostCommitReply(t *testing.T) {
	t.Parallel()
	url := testutil.PostgresDSN(t)
	db := openCrashFixture(t, url)
	e := seedTerminal(t, db)
	var armed atomic.Bool
	lossy := loseCommitDB(t, url, &armed)
	armed.Store(true)
	var p Pipeline
	err := p.Admit(t.Context(), lossy, false, e)
	var n int
	faultCheck(t, db.QueryRow(`SELECT count(*) FROM request_intents WHERE id=$1`, e.ID).Scan(&n))
	drainErr := p.Drain(t.Context(), db, false)
	t.Logf("SQL retained intent=%d available=%t drain=%v", n, p.CanDispatch(), drainErr)
	if !errors.Is(err, errAdmissionUnknown) || armed.Load() || n != 1 || p.CanDispatch() || !errors.Is(drainErr, errAdmissionUnknown) || !strings.Contains(drainErr.Error(), e.ID) {
		t.Fatal(err, p.Stats(), drainErr)
	}
}
