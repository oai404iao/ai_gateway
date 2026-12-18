package relay_test

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func diagnosticReader(t *testing.T, db *sql.DB, store *diagnostics.Store) func(string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	check(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(priv)
	check(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	check(t, err)
	cfg := auth.Config{Issuer: "issuer", Audience: "console", KeyID: "test", SigningKeyPath: filepath.Join(dir, "sign"), VerificationKeyPath: filepath.Join(dir, "verify"), AccessTokenTTLSeconds: 300, RefreshTokenTTLSeconds: 600}
	check(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0600))
	check(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	check(t, auth.BootstrapAdmin(t.Context(), db, true, "admin@example.test", "Admin", "test password for login"))
	a, err := auth.New(db, true, cfg)
	check(t, err)
	login := httptest.NewRecorder()
	a.Login(login, httptest.NewRequest("POST", "/", nil), "admin@example.test", "test password for login")
	var session struct {
		Token string `json:"access_token"`
	}
	check(t, json.Unmarshal(login.Body.Bytes(), &session))
	m := http.NewServeMux()
	store.Register(m, a)
	return func(id string) map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", "/console/v1/request-logs/"+id+"/diagnostics", nil)
		r.Header.Set("Authorization", "Bearer "+session.Token)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("admin GET diagnostics: %s", w.Body)
		}
		var v map[string]any
		check(t, json.Unmarshal(w.Body.Bytes(), &v))
		return v
	}
}

func TestRawDiagnostics(t *testing.T) {
	const first = `{"type":"response.created","response":{"id":"resp_raw"}}`
	const terminal = `{"type":"response.completed","response":{"id":"resp_raw","model":"wire-model","usage":{"input_tokens":4,"output_tokens":1,"attribution":"UNFILTERED"}}}`
	const stream = "data: " + first + "\r\n\r\nevent: response.completed\r\ndata: " + terminal + "\r\n\r\n"
	for _, tc := range []struct {
		name      string
		ws, codex bool
	}{{"general SSE", false, false}, {"general WS", true, false}, {"Codex SSE", false, true}, {"Codex WS", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			bin := ""
			if tc.codex {
				bin = os.Getenv("GATEWAY_TEST_CONNECTOR")
				if bin == "" {
					t.Skip("set GATEWAY_TEST_CONNECTOR for a real child")
				}
			}
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.ws {
					c, e := websocket.Accept(w, r, nil)
					if e != nil {
						t.Error(e)
						return
					}
					defer c.CloseNow()
					if _, _, e = c.Read(ctx); e != nil {
						t.Error(e)
						return
					}
					for _, event := range []string{first, terminal} {
						if e = c.Write(ctx, websocket.MessageText, []byte(event)); e != nil {
							t.Error(e)
							return
						}
					}
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Trace", "raw-id")
				w.Header().Set("Set-Cookie", "private-cookie")
				io.WriteString(w, stream)
			}))
			defer mock.Close()
			base := mock.URL
			if tc.codex {
				base += "/api"
			}
			svc, url := relayFixture(t, ctx, bin, base, func(s *routing.Snapshot) {
				s.Settings.Diagnostics.Full = true
				s.Settings.Diagnostics.Tail = 23
				if !tc.codex {
					for _, r := range s.Routes {
						r.Candidates[0].Connector = "general"
						r.Candidates[0].Auth = "bearer"
					}
				}
			})
			store, err := diagnostics.New(t.TempDir(), 1<<20, 7)
			check(t, err)
			defer store.Close()
			svc.Diagnostics = store
			read := diagnosticReader(t, svc.DB, store)
			hdr := http.Header{"Authorization": {"Bearer local-parity-only"}}
			if tc.ws {
				c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: hdr})
				check(t, err)
				defer c.CloseNow()
				check(t, c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model","input":"raw-prompt"}`)))
				for range 2 {
					_, _, err = c.Read(ctx)
					check(t, err)
				}
			} else {
				r, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(`{"model":"client-model","stream":true,"input":"raw-prompt"}`))
				check(t, err)
				r.Header = hdr
				r.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(r)
				check(t, err)
				defer res.Body.Close()
				out, err := io.ReadAll(res.Body)
				check(t, err)
				if strings.Contains(string(out), "UNFILTERED") || res.Header.Get("Set-Cookie") != "" || res.StatusCode != 200 {
					t.Fatalf("invalid public response: %d %s", res.StatusCode, out)
				}
			}
			var id, cost string
			for {
				check(t, svc.Drain(ctx))
				err = svc.DB.QueryRowContext(ctx, "SELECT id,cost_amount FROM request_logs").Scan(&id, &cost)
				if !errors.Is(err, sql.ErrNoRows) {
					check(t, err)
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			store.Close()
			v := read(id)
			body := stream
			if tc.ws {
				body = first + "\n" + terminal
			}
			if cost != "0.006" || v["upstream_body"] != body || v["upstream_body_bytes"] != float64(len(body)) || v["stream_tail"] != body[len(body)-23:] || v["trigger_kind"] != "completed_upstream_capture" || !strings.Contains(v["request_body"].(string), "raw-prompt") || !strings.Contains(v["terminal_frame"].(string), terminal) {
				t.Fatalf("cost=%q capture=%+v", cost, v)
			}
			if v["usage_diagnostic"].(map[string]any)["raw_usage"].(map[string]any)["attribution"] != "UNFILTERED" {
				t.Fatalf("missing usage: %+v", v)
			}
			if !tc.ws && !tc.codex {
				headers := map[string]any{}
				for _, item := range v["upstream_headers"].([]any) {
					pair := item.([]any)
					headers[pair[0].(string)] = pair[1]
				}
				if headers["set-cookie"] != "private-cookie" || headers["x-trace"] != "raw-id" {
					t.Fatal(headers)
				}
			}
		})
	}
}

func TestDiagnosticHTTPAnomaly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	const response = `{"error":{"code":"custom error","message":"未脱敏的错误"}}`
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Trace", "raw")
		w.WriteHeader(400)
		io.WriteString(w, response)
	}))
	defer mock.Close()
	s, url := relayFixture(t, ctx, "", mock.URL, func(s *routing.Snapshot) {
		s.Settings.Diagnostics.MaxBody = 40
		c := s.Routes[[2]string{"responses", "client-model"}].Candidates[0]
		c.Connector = "general"
		c.Auth = "bearer"
	})
	store, err := diagnostics.New(t.TempDir(), 4096, 7)
	check(t, err)
	defer store.Close()
	s.Diagnostics = store
	read := diagnosticReader(t, s.DB, store)
	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(`{"model":"client-model","input":"Bearer SENSITIVE"}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	check(t, err)
	if res.StatusCode != 400 || string(out) != response {
		t.Fatalf("unexpected API response %d %s", res.StatusCode, out)
	}
	check(t, s.Drain(ctx))
	var id string
	check(t, s.DB.QueryRowContext(ctx, "SELECT id FROM request_logs WHERE outcome='failed'").Scan(&id))
	v := read(id)
	if v["trigger_kind"] != "upstream_http_error" || v["upstream_status"] != float64(400) || v["upstream_body_bytes"] != float64(len(response)) || v["upstream_body_truncated"] != true || v["request_body_truncated"] != true || !strings.Contains(v["request_body"].(string), "Bearer SENSITIVE") {
		t.Fatal(v)
	}
}
