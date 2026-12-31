package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/store"
)

func docker(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s failed: %v %s", args[0], err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func temporaryPostgres(t *testing.T) (string, func(string, string) string) {
	t.Helper()
	if host := os.Getenv("DOCKER_HOST"); host != "" && !strings.HasPrefix(host, "unix://") {
		t.Fatal("requires a local Docker socket")
	}
	if endpoint := docker(t, "", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"); !strings.HasPrefix(endpoint, "unix://") {
		t.Fatal("refusing remote Docker context")
	}
	password := rand.Text()
	id := docker(t, "", "run", "--rm", "-d", "--pull=never", "--tmpfs", "/var/lib/postgresql", "-p", "127.0.0.1::5432", "-e", "POSTGRES_PASSWORD="+password, "postgres:18.4-alpine")
	t.Cleanup(func() { docker(t, "", "rm", "-f", id) })
	address := docker(t, "", "port", id, "5432/tcp")
	if !strings.HasPrefix(address, "127.0.0.1:") {
		t.Fatal("not a loopback port")
	}
	deadline := time.Now().Add(20 * time.Second)
	for exec.Command("docker", "exec", id, "pg_isready", "-h", "127.0.0.1", "-U", "postgres").Run() != nil {
		if time.Now().After(deadline) {
			t.Fatal("temporary database failed to start")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "postgres://postgres:" + password + "@" + address + "/postgres?sslmode=disable", func(sql, mock string) string {
		return docker(t, sql, "exec", "-i", id, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1", "-v", "mock="+mock, "-U", "postgres", "postgres")
	}
}

func startGateway(t *testing.T, client *http.Client, bin, dir, url string) func() string {
	t.Helper()
	cmd := exec.Command(bin, filepath.Join(dir, "gateway.toml"))
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); close(done) }()
	stop := sync.OnceFunc(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		if exit != nil {
			t.Errorf("gateway exited: %v %s", exit, logs.String())
		}
	})
	t.Cleanup(stop)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			t.Fatalf("startup failed: %v %s", exit, logs.String())
		default:
		}
		resp, err := client.Get(url + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 204 {
				return func() string { stop(); return logs.String() }
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("gateway never became healthy")
	return nil
}

// GATEWAY_PARITY_BIN=/absolute/path/to/ai-gateway go test -count=1 -v ./e2e/go_parity
func TestGatewayLocalParity(t *testing.T) {
	bin := parityBinary(t)
	dir := t.TempDir()
	dsn, query := temporaryPostgres(t)
	const policy = `UPDATE system_settings SET value=jsonb_set(value,'{upstream,connect_timeout_seconds}','3') WHERE setting_key='forwarding_policy'`
	runParity(t, bin, dir, dsn, "seed.sql", policy, query)
}

func TestGatewaySQLiteParity(t *testing.T) {
	bin := os.Getenv("GATEWAY_PARITY_SQLITE_BIN")
	if bin == "" {
		t.Skip("set GATEWAY_PARITY_SQLITE_BIN to an SQLite-enabled gateway executable")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("GATEWAY_PARITY_SQLITE_BIN must be absolute")
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "db")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(data, "gateway.sqlite")
	dsn := "sqlite://" + path
	const policy = `UPDATE gateway.system_settings SET value=json_set(value,'$.upstream.connect_timeout_seconds',3),updated_at=ag_now() WHERE setting_key='forwarding_policy'`
	runParity(t, bin, dir, dsn, "seed_sqlite.sql", policy, func(query, mock string) string {
		if mock != "" {
			// Use the store's SQL functions without migrating the database under test.
			db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(data, "fixture.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			query = strings.ReplaceAll(query, "INSERT INTO ", "INSERT INTO gateway.")
			if _, err := tx.Exec("ATTACH DATABASE ? AS gateway", path); err != nil {
				t.Fatal(err)
			}
			for _, statement := range strings.Split(query, ";") {
				if strings.TrimSpace(statement) == "" {
					continue
				}
				var args []any
				if strings.Contains(statement, ":mock") {
					args = append(args, sql.Named("mock", mock))
				}
				if _, err := tx.Exec(statement, args...); err != nil {
					t.Fatalf("fixture: %s: %v", statement, err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			return ""
		}
		db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var result []string
		for _, statement := range strings.Split(query, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			rows, err := db.Query(statement)
			if err != nil {
				t.Fatal(err)
			}
			cols, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			values := make([]string, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			for rows.Next() {
				if err := rows.Scan(ptrs...); err != nil {
					t.Fatal(err)
				}
				result = append(result, strings.Join(values, "|"))
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			rows.Close()
		}
		return strings.Join(result, "\n")
	})
}

func checkParityCatalog(t *testing.T, client *http.Client, url string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local-parity-only")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct{ Data []struct{ ID string } }
	if err := json.Unmarshal(body, &catalog); err != nil {
		t.Fatalf("doctor GET %s: %d: %v", req.URL, resp.StatusCode, err)
	}
	t.Logf("doctor GET %s: %d models=%v", req.URL, resp.StatusCode, catalog.Data)
	for _, model := range catalog.Data {
		if resp.StatusCode == http.StatusOK && model.ID == "parity-model" {
			return
		}
	}
	t.Fatal("seeded catalog unavailable")
}

func runParity(t *testing.T, bin, dir, dsn, seedFile, policyUpdate string, query func(string, string) string) {
	var calls atomic.Int32
	firstEvent := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.ContentLength <= 0 {
			t.Error("JSON upstream requires a known length")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if _, found := body["unrecognized"]; found || body["model"] != "upstream-alias" || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Authorization") != "Bearer local-mock-only" {
			t.Error("forwarded request violated header, model or allowlist contract")
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"model":"actual-chat","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":2}}}`)
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.created\"}\r\n\r\n")
			w.(http.Flusher).Flush()
			select {
			case <-firstEvent:
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
				t.Error("gateway buffered the SSE stream instead of delivering the first event")
			}
			fmt.Fprint(w, "event: response.completed\r\ndata: "+`{"type":"response.completed","response":{"model":"actual-responses","usage":{"input_tokens":4,"output_tokens":1,"attribution":{"internal":1}}}}`+"\r\n\r\n")
		default:
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mock.Close)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	conf := fmt.Sprintf(`[server]
host="127.0.0.1"
port=%d
shutdown_grace_period_seconds=5
[database]
url=%q
max_connections=10
connect_timeout_seconds=5
[runtime_config]
reload_interval_seconds=3600
`, port, dsn)
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(client.CloseIdleConnections)
	filter := "ai_gateway=info,ai_gateway::application::proxy=warn,tower_http=warn"
	sqlite := strings.HasPrefix(dsn, "sqlite:")
	if sqlite {
		filter = "ai_gateway::application::proxy=debug,ai_gateway=error,ai_gateway::request_log_metrics=info"
	}
	conf += fmt.Sprintf("[observability]\nfilter=%q\n", filter)
	if err = os.WriteFile(filepath.Join(dir, "gateway.toml"), []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	stop := startGateway(t, client, bin, dir, url)
	stop()
	seed, err := os.ReadFile(seedFile)
	if err != nil {
		t.Fatal(err)
	}
	query(string(seed)+"\n"+policyUpdate, mock.URL)
	stop = startGateway(t, client, bin, dir, url)
	if sqlite {
		checkParityCatalog(t, client, url)
	}
	for _, tc := range []struct {
		path, body, token, contains string
		status                      int
	}{
		{"chat/completions", `{"model":"parity-model","messages":[]}`, "wrong-key", "", 401},
		{"chat/completions", `{"model":"parity-model","service_tier":"ultrafast","messages":[]}`, "local-parity-only", "unsupported_service_tier", 400},
		{"chat/completions", `{"model":"parity-model","messages":[],"unrecognized":true}`, "local-parity-only", "actual-chat", 200},
		{"responses", `{"model":"parity-model","input":"hello","stream":true}`, "local-parity-only", "response.completed", 200},
	} {
		req, err := http.NewRequest("POST", url+"/v1/"+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("X-Forwarded-For", "192.0.2.1")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(resp.Body)
		if tc.path == "responses" && resp.StatusCode == 200 {
			first, readErr := reader.ReadString('\n')
			if readErr != nil || !strings.Contains(first, "response.created") {
				t.Errorf("first SSE data: %q, %v", first, readErr)
			}
			t.Logf("SSE first: %q", first)
			close(firstEvent)
		}
		out, err := io.ReadAll(reader)
		resp.Body.Close()
		t.Logf("POST %s %s: %d %q mock_calls=%d", req.URL, tc.body, resp.StatusCode, out, calls.Load())
		if err != nil || resp.StatusCode != tc.status || !bytes.Contains(out, []byte(tc.contains)) || bytes.Contains(out, []byte("attribution")) {
			t.Errorf("%s: status=%d body=%q err=%v", tc.path, resp.StatusCode, out, err)
		}
	}
	logs := stop()
	for event, want := range map[string]bool{
		"gateway ready": !sqlite, "billing database ready": true,
		"proxy_request_admitted": sqlite, "proxy_request_completed": sqlite,
		"local-parity-only": false, "local-mock-only": false, "hello": false,
	} {
		if strings.Contains(logs, event) != want {
			t.Errorf("unexpected runtime log for %q with filter %q: %s", event, filter, logs)
		}
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("mock received %d calls, want 2", n)
	}
	stop = startGateway(t, client, bin, dir, url)
	stop()
	if got := query(`SELECT value->'upstream'->>'connect_timeout_seconds' FROM system_settings WHERE setting_key='forwarding_policy'`, ""); got != "3" {
		t.Errorf("forwarding policy connect timeout after restart: %q, want 3", got)
	}
	if got := query(`SELECT c.provider_kind,p.value->'upstream'->>'default_transport'
 FROM upstream_credentials c CROSS JOIN system_settings p
 WHERE c.name='parity' AND c.transport_kind IS NULL AND p.setting_key='forwarding_policy'`, ""); got != "general|go" {
		t.Errorf("provider and inherited transport after restart: %q", got)
	}
	got := query(`SELECT l.api_operation,l.request_protocol,l.response_model,f.input_tokens,f.cached_input_tokens,f.output_tokens,s.cost_amount
 FROM request_logs l JOIN request_metering_facts f ON l.id=f.id JOIN request_settlements s ON f.id=s.request_id ORDER BY l.api_operation;
 SELECT u.balance_amount,k.quota_used_amount FROM users u JOIN api_keys k ON k.user_id=u.id WHERE u.email='parity@example.test';`, "")
	want := "chat_completion|non_stream|actual-chat|10|2|3|0.01500000\nresponses|sse|actual-responses|4|0|1|0.00600000\n9.97900000|0.02100000"
	if sqlite {
		want = "chat_completion|non_stream|actual-chat|10|2|3|0.015\nresponses|sse|actual-responses|4|0|1|0.006\n9.979|0.021"
	}
	t.Logf("after restart: %s", got)
	if got != want {
		t.Errorf("durable facts and settlement:\n%s\nwant:\n%s", got, want)
	}
}
