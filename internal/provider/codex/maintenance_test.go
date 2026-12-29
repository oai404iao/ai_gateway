package codex

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

type maintenanceSender func(*http.Request) (*http.Response, error)

func (s maintenanceSender) RoundTrip(r *http.Request) (*http.Response, error) { return s(r) }

func TestMaintenanceModels(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/backend-api/codex/models?client_version=9.8.7" || r.Header.Get("Version") != "9.8.7" || r.Header.Get("Originator") != "configured" || r.UserAgent() != "configured/9.8.7" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong discovery request")
		}
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		defer z.Close()
		io.WriteString(z, `{"models":[{"slug":"z"},{"slug":"a"},{"slug":" z "},{"slug":"hidden","supported_in_api":false}]}`)
	}))
	defer mock.Close()
	target, _ := url.Parse(mock.URL)
	send := maintenanceSender(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "chatgpt.com" {
			t.Fatal("wrong model authority")
		}
		r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, target.Host
		return mock.Client().Transport.RoundTrip(r)
	})
	cfg, _ := ParseSettings(nil)
	cfg.ClientVersion = "9.8.7"
	cfg.Originator = "configured"
	cfg.UserAgent = "configured/9.8.7"
	raw, _ := json.Marshal(cfg)
	models, err := (Provider{}).Models(t.Context(), send, provider.Account{Credential: provider.Credential{Kind: "oauth", Token: "fixture", Data: CredentialData{}}, Settings: raw})
	if err != nil || !slices.Equal(models, []string{"a", "z"}) {
		t.Fatalf("models %v: %v", models, err)
	}
}

func TestMaintenanceRejectedResponses(t *testing.T) {
	t.Parallel()
	send := func(status int, body string) maintenanceSender {
		return func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	p := Provider{}
	_, err := p.Refresh(t.Context(), send(400, `{"error":{"code":"refresh_token_reused"}}`), "fixture", provider.Account{Credential: provider.Credential{Kind: "oauth", Data: CredentialData{}}})
	if !errors.Is(err, provider.ErrRefreshInvalid) {
		t.Fatalf("invalid refresh response: %v", err)
	}
	_, err = p.Usage(t.Context(), send(200, `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":101,"limit_window_seconds":10,"reset_at":1}}}`), provider.Account{Credential: provider.Credential{Kind: "oauth", Token: "fixture", Data: CredentialData{}}})
	if err == nil {
		t.Fatal("invalid quota accepted")
	}
	_, err = identityClaims("not-a-token")
	if err == nil {
		t.Fatal("accepted invalid claims")
	}
}

func TestMaintenanceExactFields(t *testing.T) {
	t.Parallel()
	send := func(body string) maintenanceSender {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	p := Provider{}
	tokens, err := p.Refresh(t.Context(), send(`{"access_token":"header.e30.sig","refresh_token":"rotated","Refresh_Token":null}`), "old", provider.Account{Credential: provider.Credential{Kind: "oauth", Data: CredentialData{}}})
	if err != nil || tokens.Refresh == nil || *tokens.Refresh != "rotated" {
		t.Error("case sibling displaced rotated token")
	}
	_, err = p.Refresh(t.Context(), send(`{"access_token":"header.e30.sig","refresh_token":"rotated","refresh_token":null}`), "old", provider.Account{Credential: provider.Credential{Kind: "oauth", Data: CredentialData{}}})
	if err == nil {
		t.Error("accepted ambiguous rotation")
	}
	jwt := func(raw string) string {
		return "fixture." + base64.RawURLEncoding.EncodeToString([]byte(raw)) + ".test"
	}
	token := jwt(`{"sub":"user-a","Sub":"user-b","exp":1234,"Exp":0}`)
	id, err := identityClaims(token)
	if err != nil || id.User == nil || *id.User != "user-a" || id.Fedramp {
		t.Error("wrong subject or FedRAMP default")
	}
	exp, err := expiration(token)
	if err != nil || exp == nil || exp.Unix() != 1234 {
		t.Error("wrong expiry")
	}
	_, err = identityClaims(jwt(`{"sub":"user-a","https://api.openai.com/auth":{"chatgpt_account_is_fedramp":null}}`))
	if err == nil {
		t.Error("null FedRAMP accepted")
	}
	a := provider.Account{Credential: provider.Credential{Kind: "oauth", Token: "fixture", Data: CredentialData{}}}
	_, err = p.Reset(t.Context(), send(`{"code":"reset","windows_reset":null}`), a, "quota_reset", "id")
	if err == nil {
		t.Error("null reset count accepted")
	}
	out, err := p.Reset(t.Context(), send(`{"code":"no_credit"}`), a, "quota_reset", "id")
	if err != nil || out.Count != 0 || out.Outcome != "no_credit" {
		t.Error("missing reset count should default to zero")
	}
}

func TestImportedAndRotatedCredentialData(t *testing.T) {
	t.Parallel()
	jwt := func(raw string) string { return "h." + base64.RawURLEncoding.EncodeToString([]byte(raw)) + ".sig" }
	access := jwt(`{"sub":"user-a","exp":1234,"https://api.openai.com/auth":{"chatgpt_account_is_fedramp":true}}`)
	refresh := "fixture"
	p := Provider{}
	tokens := provider.Tokens{Access: &access, Refresh: &refresh}
	_, err := p.Import(t.Context(), nil, provider.ImportInput{Tokens: tokens, ProviderData: []byte(`{"user_id":"user-b"}`)})
	if err == nil {
		t.Fatal("accepted mismatched identity")
	}
	calls := 0
	verify := maintenanceSender(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/backend-api/codex/models" || r.Header.Get("ChatGPT-Account-ID") != "org" {
			t.Fatal("invalid import request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"verified"}]}`))}, nil
	})
	result, err := p.Import(t.Context(), verify, provider.ImportInput{Tokens: tokens, ProviderData: []byte(`{"account_id":"org"}`)})
	if calls != 1 || !slices.Equal(result.Models, []string{"verified"}) {
		t.Fatalf("import calls=%d models=%v err=%v", calls, result.Models, err)
	}
	imported := result.Tokens
	if err != nil || imported.Expiry == nil || imported.Expiry.Unix() != 1234 {
		t.Fatalf("import metadata: %v", err)
	}
	data, err := p.ParseCredentialData(imported.ProviderData)
	if err != nil || data != (CredentialData{AccountID: "org", UserID: "user-a", Fedramp: true}) {
		t.Fatalf("import data: %+v %v", data, err)
	}
	send := func(sub string) maintenanceSender {
		return func(r *http.Request) (*http.Response, error) {
			body := `{"id_token":"` + jwt(`{"sub":"`+sub+`"}`) + `"}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	a := provider.Account{Credential: provider.Credential{Kind: "oauth", Data: data}}
	_, err = p.Refresh(t.Context(), send("user-b"), refresh, a)
	if err == nil {
		t.Fatal("accepted changed subject")
	}
	rotated, err := p.Refresh(t.Context(), send("user-a"), refresh, a)
	if err != nil {
		t.Fatal(err)
	}
	next, err := p.ParseCredentialData(rotated.ProviderData)
	if err != nil || next != (CredentialData{AccountID: "org", UserID: "user-a"}) {
		t.Fatalf("rotated data: %+v %v", next, err)
	}
}

func TestPartialReauthorization(t *testing.T) {
	t.Parallel()
	account, user := "org", "user"
	previous := provider.Identity{Account: &account, User: &user}
	incoming := provider.Tokens{Identity: provider.Identity{Account: &account}, ProviderData: []byte(`{"account_id":"org","is_fedramp":true}`)}
	merged, err := provider.MergeIdentity(Provider{}, previous, incoming)
	if err != nil || merged.Identity.User == nil || *merged.Identity.User != user {
		t.Fatalf("missing prior user: %v", err)
	}
	data, err := Provider{}.ParseCredentialData(merged.ProviderData)
	if err != nil || data != (CredentialData{AccountID: account, UserID: user, Fedramp: true}) {
		t.Fatalf("lost private identity: %+v %v", data, err)
	}
	other := "other"
	incoming.Identity.User = &other
	if _, err = provider.MergeIdentity(Provider{}, previous, incoming); err == nil {
		t.Fatal("accepted changed user")
	}
}

func TestRedeemSpecificBenefit(t *testing.T) {
	t.Parallel()
	a := provider.Account{Credential: provider.Credential{Kind: "oauth", Token: "fixture", Data: CredentialData{}}}
	send := maintenanceSender(func(r *http.Request) (*http.Response, error) {
		var payload map[string]string
		if r.Method != "POST" || r.URL.Path != "/backend-api/wham/rate-limit-reset-credits/consume" || json.NewDecoder(r.Body).Decode(&payload) != nil || payload["credit_id"] != "benefit" || payload["redeem_request_id"] != "operation" {
			t.Fatalf("wrong redemption: %s %+v", r.URL.Path, payload)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":"reset","windows_reset":2}`))}, nil
	})
	out, err := (Provider{}).Reset(t.Context(), send, a, "benefit", "operation")
	if err != nil || out.Outcome != "reset" || out.Count != 2 {
		t.Fatalf("result: %+v %v", out, err)
	}
}
