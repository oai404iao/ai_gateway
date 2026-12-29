package codex

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

const (
	OAuthIssuer   = "https://auth.openai.com"
	backend       = "https://chatgpt.com/backend-api"
	ResponsesBase = backend + "/codex"
	oauthClient   = "app_EMoamEEZ73f0CkXaXp7hrann"
	redirectURI   = "http://localhost:1455/auth/callback"
)

var (
	_              provider.OAuth          = Provider{}
	_              provider.ModelDiscovery = Provider{}
	errMaintenance                         = errors.New("invalid codex maintenance data")
)

func (Provider) AuthorizeURL(challenge, state string, raw json.RawMessage) (string, error) {
	cfg, err := ParseSettings(raw)
	if err != nil {
		return "", err
	}
	q := url.Values{
		"response_type":              {"code"},
		"client_id":                  {oauthClient},
		"redirect_uri":               {redirectURI},
		"scope":                      {"openid profile email offline_access api.connectors.read api.connectors.invoke"},
		"code_challenge":             {challenge},
		"code_challenge_method":      {"S256"},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
		"state":                      {state},
		"originator":                 {cfg.Originator},
	}
	return OAuthIssuer + "/oauth/authorize?" + q.Encode(), nil
}
func (Provider) Callback(raw string) (string, string, error) {
	base, query, _ := strings.Cut(raw, "?")
	q, err := url.ParseQuery(query)
	code, state := strings.TrimSpace(q.Get("code")), strings.TrimSpace(q.Get("state"))
	if err != nil || base != redirectURI || strings.Contains(raw, "#") || q.Has("error") || len(q["code"]) != 1 || len(q["state"]) != 1 || code == "" || state == "" {
		return "", "", errMaintenance
	}
	return code, state, nil
}
func (Provider) Exchange(ctx context.Context, s http.RoundTripper, code, verifier string, _ json.RawMessage) (provider.Tokens, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI}, "client_id": {oauthClient}, "code_verifier": {verifier}}
	t, err := tokenRequest(ctx, s, "application/x-www-form-urlencoded", []byte(form.Encode()), false)
	if err != nil {
		return provider.Tokens{}, err
	}
	return enrich(t, CredentialData{}, false)
}
func (Provider) Refresh(ctx context.Context, s http.RoundTripper, refresh string, a provider.Account) (provider.Tokens, error) {
	old, ok := a.Credential.Data.(CredentialData)
	if !ok {
		return provider.Tokens{}, provider.ErrInvalid
	}
	b, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": oauthClient})
	t, err := tokenRequest(ctx, s, "application/json", b, true)
	if err != nil {
		return provider.Tokens{}, err
	}
	return enrich(t, old, true)
}
func tokenRequest(ctx context.Context, s http.RoundTripper, typ string, b []byte, refresh bool) (provider.Tokens, error) {
	var t provider.Tokens
	req, err := http.NewRequestWithContext(ctx, "POST", OAuthIssuer+"/oauth/token", bytes.NewReader(b))
	if err != nil {
		return t, err
	}
	req.Header.Set("Content-Type", typ)
	if err = readMaintenance(s, req, &t, refresh); err != nil {
		return t, err
	}
	for _, p := range []**string{&t.ID, &t.Access, &t.Refresh} {
		if *p == nil || **p == "" {
			if !refresh {
				return t, errMaintenance
			}
			*p = nil
			continue
		}
		if strings.TrimSpace(**p) == "" || strings.IndexFunc(**p, unicode.IsControl) >= 0 {
			return t, errMaintenance
		}
	}
	if t.ID == nil && t.Access == nil && t.Refresh == nil {
		return t, errMaintenance
	}
	return t, nil
}
func maintenanceCode(data []byte) string {
	var m struct {
		Error any    `json:"error"`
		Code  string `json:"code"`
	}
	if jsonv2.Unmarshal(data, &m) != nil {
		return ""
	}
	switch e := m.Error.(type) {
	case string:
		m.Code = e
	case map[string]any:
		if code, ok := e["code"].(string); ok {
			m.Code = code
		} else if kind, ok := e["type"].(string); ok {
			m.Code = kind
		}
	}
	return strings.ToLower(m.Code)
}
func readMaintenance(s http.RoundTripper, req *http.Request, out any, refresh bool) error {
	res, err := s.RoundTrip(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	src, closeBody, err := provider.DecodeResponse(res.Body, res.Header)
	defer closeBody()
	if err != nil {
		return errMaintenance
	}
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil || len(b) > limit {
		return errMaintenance
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		code := maintenanceCode(b)
		if refresh && (res.StatusCode == 401 || slices.Contains([]string{"refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated"}, code)) {
			return provider.ErrRefreshInvalid
		}
		// Classify the explicit code without treating a bare HTTP 401 as token revocation.
		if req.Header.Get("Authorization") != "" && (res.StatusCode == 400 || res.StatusCode == 401 || res.StatusCode == 403) && provider.ClassifyError(Provider{}, 0, code, res.Header) == "auth" {
			return provider.ErrAccessInvalid
		}
		return fmt.Errorf("codex maintenance HTTP %d", res.StatusCode)
	}
	if jsonv2.Unmarshal(b, out) != nil {
		return errMaintenance
	}
	return nil
}
func accountRequest(ctx context.Context, s http.RoundTripper, a provider.Account, path string, body []byte, out any) error {
	cfg, err := ParseSettings(a.Settings)
	if err != nil {
		return err
	}
	data, ok := a.Credential.Data.(CredentialData)
	if !ok || a.Credential.Token == "" || strings.IndexFunc(a.Credential.Token, unicode.IsControl) >= 0 {
		return errMaintenance
	}
	method := "GET"
	if body != nil {
		method = "POST"
	}
	if path == "/codex/models" {
		path += "?client_version=" + url.QueryEscape(cfg.ClientVersion)
	}
	req, err := http.NewRequestWithContext(ctx, method, backend+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	h := req.Header
	h.Set("Authorization", "Bearer "+a.Credential.Token)
	h.Set("Accept", "application/json")
	h.Set("User-Agent", cfg.UserAgent)
	h.Set("Originator", cfg.Originator)
	h.Set("Version", cfg.ClientVersion)
	if data.AccountID != "" {
		h.Set("ChatGPT-Account-ID", data.AccountID)
	}
	if data.Fedramp {
		h.Set("X-OpenAI-Fedramp", "true")
	}
	if body != nil {
		h.Set("Content-Type", "application/json")
	}
	return readMaintenance(s, req, out, false)
}
func (Provider) Models(ctx context.Context, s http.RoundTripper, a provider.Account) ([]string, error) {
	var response struct {
		Models []struct {
			Slug      *string `json:"slug"`
			Supported *bool   `json:"supported_in_api"`
		} `json:"models"`
	}
	if err := accountRequest(ctx, s, a, "/codex/models", nil, &response); err != nil {
		return nil, err
	}
	var models []string
	for _, m := range response.Models {
		if m.Slug == nil {
			return nil, errMaintenance
		}
		slug := strings.TrimSpace(*m.Slug)
		if (m.Supported == nil || *m.Supported) && slug != "" && len(slug) <= 300 {
			models = append(models, slug)
		}
	}
	slices.Sort(models)
	models = slices.Compact(models)
	if len(models) == 0 || len(models) > 10000 {
		return nil, errMaintenance
	}
	return models, nil
}

// Omitted fields default to zero, but explicit null is not a valid scalar.
type defaulted[T bool | int] struct{ value T }

func (d *defaulted[T]) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		return errMaintenance
	}
	return jsonv2.Unmarshal(b, &d.value)
}

func (Provider) Reset(ctx context.Context, s http.RoundTripper, a provider.Account, benefitID, id string) (provider.ResetResult, error) {
	var response struct {
		Code  string         `json:"code"`
		Count defaulted[int] `json:"windows_reset"`
	}
	if strings.TrimSpace(id) == "" || strings.TrimSpace(benefitID) == "" {
		return provider.ResetResult{}, provider.ErrInvalid
	}
	payload := map[string]string{"redeem_request_id": id}
	if benefitID != "quota_reset" {
		payload["credit_id"] = benefitID
	}
	b, _ := json.Marshal(payload)
	if err := accountRequest(ctx, s, a, "/wham/rate-limit-reset-credits/consume", b, &response); err != nil {
		return provider.ResetResult{}, err
	}
	out := provider.ResetResult{Outcome: response.Code, Count: response.Count.value}
	if !slices.Contains([]string{"reset", "nothing_to_reset", "already_redeemed", "no_credit"}, out.Outcome) || out.Count < 0 || out.Count > 2 {
		return out, errMaintenance
	}
	return out, nil
}
