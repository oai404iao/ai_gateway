package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	chatPath       = "/v1/chat/completions"
	responsesPath  = "/v1/responses"
	chatReply      = `{"model":"actual-chat","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":2}}}`
	responsesReply = `{"model":"actual-responses","usage":{"input_tokens":4,"output_tokens":1}}`
)

type perfCase struct {
	op, path, protocol string
	input, first, last string
	milliUSD           int
}

var perfCases = []perfCase{
	{"chat_completion", chatPath, "non_stream", `"messages":[]`, "", chatReply, 15},
	{"responses", responsesPath, "non_stream", `"input":"hello"`, "", responsesReply, 6},
	{"chat_completion", chatPath, "sse", `"messages":[],"stream":true`, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n", "data: " + chatReply + "\n\ndata: [DONE]\n\n", 15},
	{"responses", responsesPath, "sse", `"input":"hello","stream":true`, "data: {\"type\":\"response.created\"}\n\n", `data: {"type":"response.completed","response":` + responsesReply + "}\n\n", 6},
}

func TestForwardingPerf(t *testing.T) {
	raw := os.Getenv("GATEWAY_PERF_DURATION")
	if raw == "" {
		t.Skip("opt in with scripts/run-forwarding-perf.sh")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 || duration > 30*time.Minute {
		t.Fatal("duration must be positive and at most 30m")
	}
	if os.Getenv("GATEWAY_PARITY_BIN") == "" {
		t.Fatal("set GATEWAY_PARITY_BIN when opting into forwarding load")
	}
	bin := parityBinary(t)
	dsn, query := temporaryPostgres(t)
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	spool := filepath.Join(dir, "spool")
	conf := fmt.Sprintf(`[server]
host="127.0.0.1"
port=%d
[database]
url=%q
[request_logging]
spool_directory=%q
`, port, dsn, spool)
	if err := os.WriteFile(filepath.Join(dir, "gateway.toml"), []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport:     &http.Transport{MaxIdleConnsPerHost: 128},
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(client.CloseIdleConnections)
	stopInitial := startGateway(t, client, bin, dir, url)
	stopInitial()
	var calls atomic.Int64
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Model  string
			Stream bool
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer local-mock-only" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "upstream-alias" {
			http.Error(w, "invalid forwarded request", 400)
			return
		}
		for _, c := range perfCases {
			if c.path != r.URL.Path || req.Stream != (c.protocol == "sse") {
				continue
			}
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, c.first)
				w.(http.Flusher).Flush()
			} else {
				w.Header().Set("Content-Type", "application/json")
			}
			io.WriteString(w, c.last)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(mock.Close)
	seed, err := os.ReadFile("seed.sql")
	if err != nil {
		t.Fatal(err)
	}
	query(string(seed), mock.URL)
	total, spent := 0, 0
	for _, c := range perfCases {
		byType := 0
		for _, concurrency := range []int{1, 32, 128} {
			name := fmt.Sprintf("%s/%s/%d", c.op, c.protocol, concurrency)
			if !t.Run(name, func(t *testing.T) {
				stop := startGateway(t, client, bin, dir, url)
				n := c.load(t, client, url, concurrency, duration, 0)
				drain := time.Now()
				// startGateway allows ten seconds for process exit. Let larger queues shrink first.
				for time.Since(drain) < time.Minute {
					entries, err := os.ReadDir(spool)
					if err != nil {
						t.Fatal(err)
					}
					if len(entries) <= 512 {
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				stop()
				drainTime := time.Since(drain)
				if got := calls.Swap(0); got != int64(n) {
					t.Fatalf("gateway requests=%d upstream calls=%d", n, got)
				}
				total += n
				spent += n * c.milliUSD
				byType += n
				got := query(fmt.Sprintf(`SELECT (SELECT count(*) FROM request_logs),
 (SELECT count(*) FROM request_metering_facts), (SELECT count(*) FROM request_settlements),
 (SELECT count(*) FROM request_log_ingest), (SELECT count(*) FROM request_settlement_pending),
 (SELECT count(*) FROM request_logs l JOIN request_metering_facts f USING(id) JOIN request_settlements s ON s.request_id=f.id
 WHERE l.api_operation='%s' AND l.request_protocol='%s' AND l.outcome='succeeded' AND l.response_status_code=200
 AND f.api_operation=l.api_operation AND f.request_protocol=l.request_protocol AND f.outcome=l.outcome
 AND f.cost_amount=l.cost_amount AND s.cost_amount=f.cost_amount AND s.cost_amount*1000=%d AND s.currency='USD'),
 (SELECT sum(cost_amount)*1000=%d FROM request_settlements),
 (SELECT u.balance_amount*1000=10000-%d AND k.quota_used_amount*1000=%d FROM users u JOIN api_keys k ON k.user_id=u.id WHERE u.email='parity@example.test')`, c.op, c.protocol, c.milliUSD, spent, spent, spent), "")
				if want := fmt.Sprintf("%d|%d|%d|0|0|%d|t|t", total, total, total, byType); got != want {
					t.Fatalf("logs|facts|receipts|ingest|pending|matched|amount_ok|balance_quota_ok: got %s want %s", got, want)
				}
				entries, err := os.ReadDir(spool)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasSuffix(entry.Name(), ".slot") {
						t.Fatalf("slot left after shutdown: %s", entry.Name())
					}
				}
				t.Logf("calls=%d drain=%s cumulative logs=facts=receipts=%d cost=%d.%03d USD", n, drainTime, total, spent/1000, spent%1000)
				c.load(t, client, mock.URL, concurrency, 0, n)
				if got := calls.Swap(0); got != int64(n) {
					t.Fatalf("direct requests=%d upstream calls=%d", n, got)
				}
			}) {
				return
			}
		}
	}
}

func (c perfCase) load(t *testing.T, client *http.Client, url string, workers int, duration time.Duration, count int) int {
	t.Helper()
	label, model, key := "gateway", "parity-model", "local-parity-only"
	if count > 0 {
		label, model, key = "direct", "upstream-alias", "local-mock-only"
	}
	body := `{"model":"` + model + `",` + c.input + `}`
	expected := c.first + c.last
	contentType := "application/json"
	if c.protocol == "sse" {
		contentType = "text/event-stream"
	}
	var wg sync.WaitGroup
	type samples struct{ first, total []time.Duration }
	results := make([]samples, workers)
	gate := make(chan struct{})
	var start time.Time
	for i := range workers {
		wg.Go(func() {
			<-gate
			for j := i; ; j += workers {
				if t.Failed() || (count > 0 && j >= count) || (count == 0 && j >= workers && time.Since(start) >= duration) {
					return
				}
				req, err := http.NewRequest("POST", url+c.path, strings.NewReader(body))
				if err != nil {
					t.Error(err)
					return
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+key)
				begin := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				var first [1]byte
				firstN, firstErr := io.ReadFull(resp.Body, first[:])
				ttfb := time.Since(begin)
				rest, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(len(expected))))
				resp.Body.Close()
				elapsed := time.Since(begin)
				if resp.StatusCode != 200 || firstErr != nil || readErr != nil || string(first[:firstN])+string(rest) != expected || resp.Header.Get("Content-Type") != contentType {
					t.Errorf("%s invalid response: status=%d type=%q bytes=%d first=%v read=%v", label, resp.StatusCode, resp.Header.Get("Content-Type"), len(rest)+firstN, firstErr, readErr)
					return
				}
				results[i].first = append(results[i].first, ttfb)
				results[i].total = append(results[i].total, elapsed)
			}
		})
	}
	start = time.Now()
	close(gate)
	wg.Wait()
	elapsed := time.Since(start)
	if t.Failed() {
		t.FailNow()
	}
	var first, total []time.Duration
	for _, s := range results {
		first = append(first, s.first...)
		total = append(total, s.total...)
	}
	slices.Sort(first)
	slices.Sort(total)
	n := len(total)
	t.Logf("%s n=%d elapsed=%s rps=%.1f p50=%s p95=%s p99=%s first_byte_p99=%s", label, n, elapsed, float64(n)/elapsed.Seconds(), total[(50*n-1)/100], total[(95*n-1)/100], total[(99*n-1)/100], first[(99*n-1)/100])
	return n
}
