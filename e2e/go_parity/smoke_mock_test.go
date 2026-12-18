package e2e

import (
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
)

func smokeSettings() map[string]string {
	return map[string]string{
		"REAL_UPSTREAM_BASE_URL":               "https://default.invalid",
		"REAL_UPSTREAM_API_KEY":                "default-token",
		"REAL_UPSTREAM_CHAT_COMPLETIONS_MODEL": "mock-chat",
		"REAL_UPSTREAM_RESPONSES_MODEL":        "mock-responses",
		"REAL_UPSTREAM_WEBSOCKET_BASE_URL":     "https://ws.invalid",
		"REAL_UPSTREAM_WEBSOCKET_API_KEY":      "ws-token",
		"REAL_UPSTREAM_IMAGES_BASE_URL":        "https://images.invalid",
		"REAL_UPSTREAM_IMAGES_API_KEY":         "images-token",
		"REAL_UPSTREAM_IMAGES_MODEL":           "mock-images",
		"REAL_UPSTREAM_SEARCH_BASE_URL":        "https://search.invalid",
		"REAL_UPSTREAM_SEARCH_API_KEY":         "search-token",
		"REAL_UPSTREAM_SEARCH_MODEL":           "mock-search",
	}
}

func TestSmokeModes(t *testing.T) {
	env := smokeSettings()
	get := func(k string) string { return env[k] }
	for mode, want := range map[string]string{"images-edit-only": "images_edit", "search-only": "web_search"} {
		cases, err := smokePlan(mode, get)
		if err != nil || len(cases) != 1 || cases[0].operation != want {
			t.Error(mode)
		}
	}
	for _, bad := range []string{"WEBSOCKET_BASE_URL", "SEARCH_MODEL", "IMAGES_API_KEY", "RESPONSES_MODEL"} {
		env = smokeSettings()
		delete(env,
			"REAL_UPSTREAM_"+bad)
		if _, err := smokePlan("all", get); err == nil {
			t.Error(bad)
		}
	}
	env = smokeSettings()
	env["REAL_UPSTREAM_RESPONSES_PROFILE"] = "codex_oauth"
	if _, err := smokePlan("all", get); err == nil {
		t.Error("unconfirmed Codex gateway")
	}
	env = smokeSettings()
	env["REAL_UPSTREAM_BASE_URL"] = "http://default.invalid"
	if _, err := smokePlan("all", get); err == nil {
		t.Error("insecure URL")
	}
	env = smokeSettings()
	for k := range env {
		if strings.HasPrefix(k, "REAL_UPSTREAM_IMAGES_") || strings.HasPrefix(k, "REAL_UPSTREAM_SEARCH_") || strings.HasPrefix(k, "REAL_UPSTREAM_WEBSOCKET_") {
			delete(env, k)
		}
	}
	if cases, err := smokePlan("all", get); err != nil || len(cases) != 5 || cases[4].upstream != cases[3].upstream {
		t.Error("default target inheritance")
	}
	for _, mode := range []string{"images-edit-only", "search-only", "invalid"} {
		if _, err := smokePlan(mode, get); err == nil {
			t.Error("missing dedicated settings", mode)
		}
	}
	if smokeSummary([]byte("data: {\"choices\":[{\"delta\":{}}],\"usage\":{}}\n\n"), true) != nil {
		t.Error("accepted nonterminal usage")
	}
}

func TestSmokeLoopback(t *testing.T) {
	env := smokeSettings()
	get := func(k string) string { return env[k] }
	cases, err := smokePlan("all", get)
	if err != nil || len(cases) != 8 {
		t.Fatal("incomplete plan")
	}
	env["REAL_UPSTREAM_RESPONSES_PROFILE"] = "codex_oauth"
	env["REAL_UPSTREAM_CODEX_GATEWAY_CONFIRMED"] = "1"
	codex, err := smokePlan("all", get)
	if err != nil || len(codex) != 7 {
		t.Fatal("invalid Codex plan")
	}
	for _, c := range codex {
		if strings.HasPrefix(c.operation, "responses") {
			cases = append(cases, c)
		}
	}
	for _, c := range cases {
		label := c.operation + "/" + c.protocol
		if c.codex {
			label = "codex/" + label
		}
		t.Run(label, func(t *testing.T) {
			var calls atomic.Int32
			name, _, _ := strings.Cut(strings.TrimPrefix(c.upstream.base, "https://"), ".")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+name+"-token" || r.URL.Path != "/mock"+c.path {
					t.Error("wrong upstream credentials or path")
				}
				const usage = `{"input_tokens":10,"output_tokens":3,"input_tokens_details":{"cached_tokens":2,"cache_write_tokens":1},"output_tokens_details":{"reasoning_tokens":1}}`
				const terminal = `{"type":"response.completed","response":{"id":"r1","usage":` + usage + `}}`
				if c.protocol == "websocket" {
					conn, err := websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.CloseNow()
					_, body, err := conn.Read(r.Context())
					if err != nil || !strings.Contains(string(body), c.upstream.model) || strings.Contains(string(body), "max_output_tokens") != c.codex {
						t.Error("bad create")
					}
					if conn.Write(r.Context(), websocket.MessageText, []byte(terminal)) != nil {
						t.Error("send terminal")
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if c.operation == "images_edit" {
					file, _, err := r.FormFile("image")
					if err != nil {
						t.Error(err)
						return
					}
					defer file.Close()
					cfg, err := png.DecodeConfig(file)
					if err != nil || cfg.Width != 1024 || cfg.Height != 1024 || r.FormValue("model") != c.upstream.model {
						t.Error("bad edit payload")
					}
				} else {
					var msg map[string]any
					if json.NewDecoder(r.Body).Decode(&msg) != nil || msg["model"] != c.upstream.model {
						t.Error("bad model")
					}
					if c.operation == "web_search" && (msg["commands"] == nil || msg["input"] != nil) {
						t.Error("bad search payload")
					}
				}
				if c.protocol == "sse" {
					w.Header().Set("Content-Type", "text/event-stream")
					if c.operation == "responses" {
						io.WriteString(w, "data: "+terminal+"\n\n")
					} else {
						io.WriteString(w, "data: "+`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1}}`+"\n\ndata: [DONE]\n\n")
					}
					return
				}
				switch c.operation {
				case "web_search":
					io.WriteString(w, `{"output":"found"}`)
				case "chat_completion":
					io.WriteString(w, `{"usage":{"prompt_tokens":4,"completion_tokens":1}}`)
				default:
					io.WriteString(w, `{"data":[{"b64_json":"YWJj"}],"usage":`+usage+`}`)
				}
			}))
			defer server.Close()
			c.upstream.base = server.URL + "/mock"
			if c.codex && c.protocol == "sse" {
				h := make(http.Header)
				wire := smokeRequest(t, c, h)
				z, err := zstd.NewReader(nil)
				if err != nil {
					t.Fatal(err)
				}
				defer z.Close()
				if _, err = z.DecodeAll(wire, nil); err != nil || h.Get("Content-Encoding") != "zstd" {
					t.Fatal("expected zstd")
				}
			}
			runSmoke(t, c)
			if calls.Load() != 1 {
				t.Fatal("unexpected retry")
			}
		})
	}
}
