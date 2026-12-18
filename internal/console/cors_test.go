package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	ui "github.com/oai404iao/ai_gateway/web/console"
)

func TestInvalidConsoleOrigins(t *testing.T) {
	db, cfg := consoleConfig(t)
	for _, origins := range [][]string{
		{"*"}, {"null"}, {"ftp://example.test"}, {"https://user@example.test"},
		{"https://example.test/path"}, {"https://example.test", "https://example.test"},
	} {
		cfg.Console.Origins = origins
		if _, err := Handler(db, true, cfg, nil, nil, nil); err == nil {
			t.Errorf("accepted invalid console origins %q", origins)
		}
	}
}

func TestConsoleCORS(t *testing.T) {
	const trusted = "https://app.example.test:8443"
	const foreign = "https://other.example.test"
	h, _ := testConsole(t, trusted)
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequest("POST", srv.URL+"/console/v1/auth/refresh", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Add("Origin", trusted)
	req.Header.Add("Origin", foreign)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("granted access to ambiguous Origin")
	}
	for _, tc := range []struct {
		name, method, origin string
		status               int
	}{
		{"no origin", "GET", "", 401},
		{"untrusted read still authenticates", "GET", foreign, 401},
		{"trusted read still authenticates", "GET", trusted, 401},
		{"trusted preflight", "OPTIONS", trusted, 204},
		{"untrusted preflight", "OPTIONS", foreign, 204},
		{"trusted write still authenticates", "PATCH", trusted, 401},
		{"untrusted write", "PATCH", foreign, 403},
		{"opaque origin", "PATCH", "null", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, srv.URL+"/console/v1/system/settings/upstream", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.method == "GET" {
				req.URL.Path = "/console/v1/me"
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			if tc.method == "OPTIONS" {
				req.Header.Set("Access-Control-Request-Method", "PATCH")
				req.Header.Set("Access-Control-Request-Headers", "authorization, if-match, x-plugin-authorization")
			}
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != tc.status {
				t.Fatalf("got %d, want %d", res.StatusCode, tc.status)
			}
			if res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(res.Header.Get("Vary"), "Origin") {
				t.Errorf("cache headers: %v", res.Header)
			}
			if tc.method == "OPTIONS" {
				for _, field := range []string{"Access-Control-Request-Method", "Access-Control-Request-Headers"} {
					if !strings.Contains(res.Header.Get("Vary"), field) {
						t.Errorf("Vary missing %s", field)
					}
				}
			}
			if tc.origin != trusted {
				for key := range res.Header {
					if strings.HasPrefix(key, "Access-Control-") {
						t.Errorf("unexpected %s", key)
					}
				}
				return
			}
			if res.Header.Get("Access-Control-Allow-Origin") != trusted || res.Header.Get("Access-Control-Allow-Credentials") != "true" {
				t.Fatalf("missing trusted credentials: %v", res.Header)
			}
			if tc.method == "OPTIONS" {
				if !strings.Contains(res.Header.Get("Access-Control-Allow-Methods"), "PATCH") || !strings.Contains(res.Header.Get("Access-Control-Allow-Headers"), "X-Plugin-Authorization") {
					t.Errorf("preflight: %v", res.Header)
				}
			} else if !strings.Contains(res.Header.Get("Access-Control-Expose-Headers"), "ETag") {
				t.Error("ETag unavailable")
			}
		})
	}
}

func TestProxiedSession(t *testing.T) {
	h, db := testConsole(t)
	if err := auth.BootstrapAdmin(t.Context(), db, true, "owner@example.test", "Owner", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	const same = "https://console.example.test"
	const external = "https://external.example.test"
	var cookie *http.Cookie
	post := func(action, host, origin, site, body string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequest("POST", srv.URL+"/console/v1/auth/"+action, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "external.example.test")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.StatusCode != want || res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s from %q: got %d, want %d without CORS", action, origin, res.StatusCode, want)
		}
		return res
	}
	login := post("login", "console.example.test", same, "", `{"email":"owner@example.test","password":"correct horse battery"}`, 200)
	if len(login.Cookies()) != 1 {
		t.Fatal("missing login cookie")
	}
	cookie = login.Cookies()[0]
	post("refresh", "console.example.test", external, "", "", 403)
	post("refresh", "console.example.test", same, "cross-site", "", 403)
	post("refresh", "console.example.test", "", "cross-site", "", 403)
	refresh := post("refresh", "internal:3001", same, "same-origin", "", 200)
	var session struct {
		Token string `json:"access_token"`
	}
	if err := json.NewDecoder(refresh.Body).Decode(&session); err != nil || session.Token == "" || len(refresh.Cookies()) != 1 || refresh.Cookies()[0].Value == cookie.Value {
		t.Fatal("session did not rotate")
	}
}

func TestConsoleStaticOrigin(t *testing.T) {
	if ui.Assets() == nil {
		t.Skip("build with -tags console")
	}
	h, _ := testConsole(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, origin := range []string{"", "https://console.example.test"} {
		req, err := http.NewRequest("GET", srv.URL+"/theme-init.js", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "console.example.test"
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), "javascript") || !strings.Contains(res.Header.Get("Vary"), "Origin") {
			t.Errorf("script from %q: %s %v", origin, res.Status, res.Header)
		}
	}
}
