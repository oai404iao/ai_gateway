package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestGateway(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "gateway")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build gateway: %v %s", err, out)
	}
	t.Run("Arguments", func(t *testing.T) { t.Parallel(); gatewayArguments(t, binary) })
	t.Run("Startup", func(t *testing.T) { t.Parallel(); gatewayStartup(t, binary) })
	t.Run("Grace", func(t *testing.T) { t.Parallel(); gatewayGrace(t, binary) })
	t.Run("Force", func(t *testing.T) { t.Parallel(); gatewayForce(t, binary) })
	t.Run("SettlementShutdown", func(t *testing.T) { t.Parallel(); gatewaySettlementShutdown(t, binary) })
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func gatewayArguments(t *testing.T, binary string) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--config"}, "flag needs an argument: -config"},
		{[]string{"--password-stdin=private_marker"}, "invalid boolean value for -password-stdin"},
		{[]string{"--private_marker"}, "unknown flag"},
		{[]string{"private_marker"}, "unexpected positional argument"},
	} {
		cmd := exec.CommandContext(t.Context(), binary, append([]string{"serve"}, tc.args...)...)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("stage=arguments")) || !bytes.Contains(out, []byte(tc.want)) || bytes.Contains(out, []byte("private_marker")) {
			t.Errorf("expected sanitized argument error: %s", tc.want)
		}
	}
}

const createdSSE = "data: {\"type\":\"response.created\"}\n\n"
const finalSSE = `data: {"type":"response.completed","response":{"usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n"

type processFixture struct {
	binary, dsn string
	db          *sql.DB
	grace       int
	calls       atomic.Int32
	release     chan struct{}
}

func newProcessFixture(t *testing.T, binary string) *processFixture {
	t.Helper()
	f := &processFixture{binary: binary, grace: 5, release: make(chan struct{})}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Method == "GET" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			ctx := t.Context()
			if _, _, err = c.Read(ctx); err != nil {
				return
			}
			c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"first"}}`))
			select {
			case <-ctx.Done():
				return
			case <-f.release:
			}
			c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"first","usage":{"input_tokens":4,"output_tokens":1}}}`))
			c.Read(ctx)
			return
		}
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, createdSSE)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-f.release:
		}
		io.WriteString(w, finalSSE)
	}))
	t.Cleanup(mock.Close)
	f.db, f.dsn = testutil.ParityDB(t, mock.URL, "responses-ws")
	if strings.HasPrefix(f.dsn, "sqlite:") {
		check(t, f.db.Close())
		f.db = nil
	}
	return f
}

func loopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type gatewayProcess struct {
	cmd  *exec.Cmd
	addr string
	logs bytes.Buffer
	done chan struct{}
	err  error
}

func (f *processFixture) start(t *testing.T, port int, extra string) *gatewayProcess {
	t.Helper()
	return f.startWithStderr(t, port, extra, nil)
}

func (f *processFixture) startWithStderr(t *testing.T, port int, extra string, stderr io.Writer) *gatewayProcess {
	t.Helper()
	dir := t.TempDir()
	cfg := fmt.Sprintf(`[server]
port=%d
shutdown_grace_period_seconds=%d
[database]
url=%q
max_connections=1
[transport]
socket=%q
%s`, port, f.grace, f.dsn, cmp.Or(os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET"), filepath.Join(dir, "unused.sock")), extra)
	check(t, os.WriteFile(filepath.Join(dir, "test.toml"), []byte(cfg), 0600))
	p := &gatewayProcess{cmd: exec.Command(f.binary, "test.toml"), addr: fmt.Sprintf("127.0.0.1:%d", port), done: make(chan struct{})}
	p.cmd.Dir, p.cmd.Stderr = dir, cmp.Or[io.Writer](stderr, &p.logs)
	check(t, p.cmd.Start())
	go func() { p.err = p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() { p.cmd.Process.Kill(); <-p.done })
	return p
}

func (p *gatewayProcess) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(6 * time.Second):
		t.Fatal("gateway did not exit")
	}
	return nil
}

func (p *gatewayProcess) ready(t *testing.T) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		res, err := client.Get("http://" + p.addr + "/health")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 204 {
				return
			}
		}
		select {
		case <-p.done:
			t.Fatalf("gateway exited before ready: %v %s", p.err, p.logs.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("gateway not ready")
}

func (p *gatewayProcess) failedStart(t *testing.T, reason string) {
	t.Helper()
	if p.wait(t) == nil || p.cmd.ProcessState.ExitCode() != 1 || strings.Contains(p.logs.String(), "gateway ready") || !strings.Contains(p.logs.String(), reason) {
		t.Fatalf("expected startup failure %q: %v %s", reason, p.err, p.logs.String())
	}
	t.Logf("startup rejected before ready: %s", reason)
}

func (p *gatewayProcess) stop(t *testing.T) {
	t.Helper()
	check(t, p.cmd.Process.Signal(syscall.SIGTERM))
	if err := p.wait(t); err != nil {
		t.Fatalf("stop: %v %s", err, p.logs.String())
	}
}

func (p *gatewayProcess) sse(t *testing.T, ctx context.Context) *bufio.Reader {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+p.addr+"/v1/responses", strings.NewReader(`{"model":"client-model","input":"hello","stream":true}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	t.Cleanup(func() { res.Body.Close() })
	r := bufio.NewReader(res.Body)
	line, err := r.ReadString('\n')
	if err != nil || res.StatusCode != 200 || !strings.Contains(line, "response.created") {
		t.Fatalf("SSE %d: %v %q", res.StatusCode, err, line)
	}
	return r
}

func (p *gatewayProcess) dial(t *testing.T, ctx context.Context) *websocket.Conn {
	t.Helper()
	ws, _, err := websocket.Dial(ctx, "ws://"+p.addr+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	check(t, err)
	t.Cleanup(func() { ws.CloseNow() })
	return ws
}

func (p *gatewayProcess) streams(t *testing.T) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	t.Cleanup(cancel)
	r := p.sse(t, ctx)
	ws := p.dial(t, ctx)
	check(t, ws.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
	_, first, err := ws.Read(ctx)
	check(t, err)
	if !bytes.Contains(first, []byte("response.created")) {
		t.Fatal(string(first))
	}
	return func() {
		t.Helper()
		tail, err := io.ReadAll(r)
		check(t, err)
		_, last, err := ws.Read(ctx)
		check(t, err)
		if !bytes.Contains(tail, []byte("response.completed")) || !bytes.Contains(last, []byte("response.completed")) {
			t.Fatalf("SSE %s WS %s", tail, last)
		}
		t.Log("SSE and WS completed")
	}
}

type processLedger struct {
	Active, Orphaned, Reconcile, Facts, Receipts int
	Charged                                      float64
}

func (f *processFixture) ledger(t *testing.T, want processLedger) {
	t.Helper()
	db := f.db
	if db == nil {
		var err error
		db, err = store.Open(t.Context(), f.dsn)
		check(t, err)
		defer db.Close()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		var got processLedger
		check(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM request_intents WHERE failure_code IS NULL),
 (SELECT count(*) FROM request_intents WHERE failure_code='orphaned' AND failed_terminal IS NULL),
 (SELECT count(*) FROM request_intents WHERE failure_code='reconcile' AND failed_terminal IS NOT NULL),
 (SELECT count(*) FROM request_metering_facts),count(*),COALESCE(sum(CAST(cost_amount AS NUMERIC)),0) FROM request_settlements`).Scan(&got.Active, &got.Orphaned, &got.Reconcile, &got.Facts, &got.Receipts, &got.Charged))
		if got == want {
			t.Logf("SQL %+v", got)
			return
		}
		if got.Receipts >= want.Receipts {
			t.Fatalf("SQL %+v want %+v", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
