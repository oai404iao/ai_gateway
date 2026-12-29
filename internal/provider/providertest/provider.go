// Package providertest supplies a subscription adapter for gateway tests only.
package providertest

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

const Kind = "test_subscription"
const callback = "http://localhost:1455/auth/callback"

type Provider struct{ Base string }

func Registry(base ...string) *provider.Registry {
	var p Provider
	if len(base) > 0 {
		p.Base = base[0]
	}
	return builtin.New(p)
}
func (p Provider) base() string { return cmp.Or(p.Base, "https://subscription.test") }
func (p Provider) Descriptor() provider.Descriptor {
	return provider.Descriptor{ID: Kind, DisplayName: "Test Subscription", DefaultBase: p.base(), Operations: map[string]provider.OperationSpec{
		"responses": {Credentials: []string{"oauth"}, Stream: provider.Optional},
	}, Targets: map[provider.Purpose]string{provider.Exchange: p.base(), provider.Refresh: p.base(), provider.Usage: p.base()}}
}

type CredentialData struct {
	WorkspaceID string `json:"workspace_id"`
}

func (CredentialData) CredentialData() {}
func (Provider) ParseCredentialData(raw json.RawMessage) (provider.CredentialData, error) {
	var d CredentialData
	if json.Unmarshal(raw, &d) != nil || strings.TrimSpace(d.WorkspaceID) == "" || strings.ContainsAny(d.WorkspaceID, "\r\n") {
		return nil, provider.ErrInvalid
	}
	return d, nil
}
func authenticate(h http.Header, c provider.Credential) error {
	d, ok := c.Data.(CredentialData)
	if !ok || c.Kind != "oauth" || c.Token == "" || d.WorkspaceID == "" {
		return provider.ErrInvalid
	}
	h.Set("Authorization", "Bearer "+c.Token)
	h.Set("X-Workspace-ID", d.WorkspaceID)
	return nil
}
func (Provider) Prepare(ctx context.Context, in provider.Input) (*http.Request, error) {
	in.Headers = in.Headers.Clone()
	if in.Headers == nil {
		in.Headers = make(http.Header)
	}
	if in.Operation != "responses" || authenticate(in.Headers, in.Credential) != nil {
		if in.Upload != nil {
			in.Upload.Close()
		}
		return nil, provider.ErrInvalid
	}
	if in.Path == "" {
		in.Path = "/v1/responses"
	}
	return in.Request(ctx)
}
func (Provider) Observer(op string, sse bool) upstream.Observation {
	return upstream.NewObserver(op, sse)
}
func (p Provider) AuthorizeURL(challenge, state string, _ json.RawMessage) (string, error) {
	q := url.Values{"redirect_uri": {callback}, "state": {state}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "response_type": {"code"}}
	return p.base() + "/authorize?" + q.Encode(), nil
}
func (Provider) Callback(raw string) (string, string, error) {
	base, query, _ := strings.Cut(raw, "?")
	q, err := url.ParseQuery(query)
	if err != nil || base != callback || strings.Contains(raw, "#") || q.Has("error") || len(q["code"]) != 1 || len(q["state"]) != 1 || q.Get("code") == "" || q.Get("state") == "" {
		return "", "", provider.ErrInvalid
	}
	return q.Get("code"), q.Get("state"), nil
}
func (p Provider) Exchange(ctx context.Context, s http.RoundTripper, code, verifier string, _ json.RawMessage) (provider.Tokens, error) {
	return p.tokens(ctx, s, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}}, nil)
}
func (p Provider) Refresh(ctx context.Context, s http.RoundTripper, refresh string, a provider.Account) (provider.Tokens, error) {
	return p.tokens(ctx, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}}, a.Credential.Data)
}
func (p Provider) tokens(ctx context.Context, s http.RoundTripper, form url.Values, prior provider.CredentialData) (provider.Tokens, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", p.base()+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return provider.Tokens{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	raw, err := read(s, req)
	if err != nil {
		return provider.Tokens{}, err
	}
	var v struct {
		CredentialData
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Seconds int    `json:"expires_in"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Access == "" || v.Refresh == "" || v.WorkspaceID == "" || v.Seconds <= 0 || prior != nil && prior != v.CredentialData {
		return provider.Tokens{}, provider.ErrInvalid
	}
	expiry := time.Now().UTC().Add(time.Duration(v.Seconds) * time.Second)
	data, _ := json.Marshal(v.CredentialData)
	return provider.Tokens{Access: &v.Access, Refresh: &v.Refresh, Expiry: &expiry, ProviderData: data, Identity: provider.Identity{Account: &v.WorkspaceID}}, nil
}
func (p Provider) Usage(ctx context.Context, s http.RoundTripper, a provider.Account) (provider.QuotaSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", p.base()+"/usage", nil)
	if err != nil {
		return provider.QuotaSnapshot{}, err
	}
	if err = authenticate(req.Header, a.Credential); err != nil {
		return provider.QuotaSnapshot{}, err
	}
	raw, err := read(s, req)
	if err != nil {
		return provider.QuotaSnapshot{}, err
	}
	var usage struct {
		Allowed *bool `json:"allowed"`
		Limited *bool `json:"limit_reached"`
	}
	if json.Unmarshal(raw, &usage) != nil || usage.Allowed == nil {
		return provider.QuotaSnapshot{}, provider.ErrInvalid
	}
	state := "available"
	if !*usage.Allowed || usage.Limited != nil && *usage.Limited {
		state = "exhausted"
	}
	source := provider.FundingSource{
		ID: "subscription", Kind: "subscription", Scope: provider.Scope{Kind: "workspace"},
		Availability: state,
	}
	return provider.QuotaSnapshot{ObservedAt: time.Now().UTC(), Funding: []provider.FundingSource{source}}, nil
}
func read(s http.RoundTripper, req *http.Request) (json.RawMessage, error) {
	res, err := s.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	const limit = 1 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit || res.StatusCode != 200 || !json.Valid(b) {
		return nil, provider.ErrUnavailable
	}
	return b, nil
}

func (Provider) ObserveFunding(h http.Header, _ upstream.Facts) provider.FundingObservation {
	return provider.FundingObservation{Source: h.Get("X-Test-Funding-Source"), CreditsCost: h.Get("X-Test-Credits-Cost"), CreditsUnit: h.Get("X-Test-Credits-Unit")}
}
