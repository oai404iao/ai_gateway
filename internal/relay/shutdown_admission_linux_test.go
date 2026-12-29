package relay_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type admissionCommit struct {
	net.Conn
	pause func()
}

func (c admissionCommit) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if bytes.Contains(b[:n], []byte("commit\x00")) {
		c.pause()
	}
	return n, err
}

func TestShutdownAdmissionCommit(t *testing.T) {
	t.Parallel()
	raw := os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES")
	if raw == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	for _, tc := range []struct {
		model, outcome   string
		status, receipts int
	}{
		{"client-model", "failed/zero_by_policy", 503, 1},
		{"missing-model", "rejected/not_applicable", 404, 0},
	} {
		t.Run(tc.model, func(t *testing.T) {
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
			defer mock.Close()
			s := publicationService(t, mock.URL)
			db := s.DB
			cfg, err := pgx.ParseConfig(raw)
			check(t, err)
			check(t, db.QueryRow(`SELECT current_database()`).Scan(&cfg.Database))
			held, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			pause := sync.OnceFunc(func() { close(held); <-release })
			dial := cfg.DialFunc
			cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := dial(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return admissionCommit{c, pause}, nil
			}
			s.DB = stdlib.OpenDB(*cfg)
			defer s.DB.Close()
			h := s.Handler()
			defer s.Close()
			defer resume()
			req := streamRequest(t.Context())
			req.Body = io.NopCloser(strings.NewReader(`{"model":"` + tc.model + `","stream":true}`))
			req.ContentLength = -1
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(w, req) }()
			select {
			case <-held:
			case <-done:
				t.Fatal(w.Code, w.Body)
			case <-time.After(3 * time.Second):
				t.Fatal("no admission COMMIT")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var id string
			for {
				err = db.QueryRowContext(ctx, `SELECT id FROM request_intents`).Scan(&id)
				if !errors.Is(err, sql.ErrNoRows) {
					check(t, err)
					break
				}
				time.Sleep(time.Millisecond)
			}
			s.BeginDrain()
			time.Sleep(125 * time.Millisecond)
			resume()
			<-done
			check(t, s.Drain(ctx))
			var intents, receipts int
			var outcome string
			var charged bool
			check(t, db.QueryRow(`SELECT (SELECT count(*) FROM request_intents),f.outcome||'/'||f.amount_state,
 (SELECT count(*) FROM request_settlements WHERE request_id=f.id),
 EXISTS(SELECT FROM request_settlements WHERE cost_amount<>0)
 FROM request_metering_facts f WHERE f.id=$1 AND f.upstream_outcome='not_started'`, id).Scan(&intents, &outcome, &receipts, &charged))
			t.Logf("status=%d upstream calls=%d SQL intents=%d same UUID not_started=%s receipts=%d charged=%t", w.Code, calls.Load(), intents, outcome, receipts, charged)
			if w.Code != tc.status || calls.Load() != 0 || intents != 0 || outcome != tc.outcome || receipts != tc.receipts || charged {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
}

func TestShutdownErrorResponse(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		w.(http.Flusher).Flush()
		close(entered)
		select {
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
			t.Error("leak")
		}
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/v1/responses", strings.NewReader(`{"model":"client-model","input":"hi"}`))
		req.Header.Set("Authorization", "Bearer local-parity-only")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if res != nil {
			res.Body.Close()
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	time.Sleep(100 * time.Millisecond)
	s.BeginDrain()
	time.Sleep(100 * time.Millisecond)
	s.ForceClose()
	s.Wait()
	check(t, s.Drain(ctx))
	err := <-done
	check(t, ctx.Err())
	var res, reason string
	check(t, s.DB.QueryRow(`SELECT f.outcome||'/'||f.upstream_outcome||'/'||f.delivery_outcome||'/'||f.upstream_status_code,l.error_code FROM request_metering_facts f JOIN request_logs l ON l.id=f.id`).Scan(&res, &reason))
	t.Logf("SQL actual %s log reason=%s client context err=%v client read err=%v", res, reason, ctx.Err(), err)
	if reason != "server_shutting_down" || res != "cancelled/failed/disconnected/503" {
		t.Fatal("server forced close should not blame client or erase upstream 503")
	}
}
