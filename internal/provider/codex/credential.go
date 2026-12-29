package codex

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"
	"strings"
	"unicode"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

type CredentialData struct {
	AccountID, UserID string
	Fedramp           bool
}

func (CredentialData) CredentialData() {}

type storedData struct {
	Account *string `json:"account_id"`
	User    *string `json:"user_id"`
	Fedramp bool    `json:"is_fedramp"`
}

func (Provider) ParseCredentialData(raw json.RawMessage) (provider.CredentialData, error) {
	var v *storedData
	if jsonv2.Unmarshal(raw, &v) != nil || v == nil {
		return nil, provider.ErrInvalid
	}
	d := CredentialData{Fedramp: v.Fedramp}
	for _, field := range []struct {
		src *string
		dst *string
	}{{v.Account, &d.AccountID}, {v.User, &d.UserID}} {
		if field.src != nil {
			s := strings.TrimSpace(*field.src)
			if s == "" || len(s) > 300 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
				return nil, provider.ErrInvalid
			}
			*field.dst = s
		}
	}
	return d, nil
}
func (p Provider) Import(ctx context.Context, sender http.RoundTripper, in provider.ImportInput) (provider.ImportResult, error) {
	t, err := p.importTokens(in.Tokens, in.ProviderData)
	if err != nil || !t.Identity.MatchesDeclared(in.Tokens.Identity) {
		return provider.ImportResult{}, provider.ErrInvalid
	}
	data, err := p.ParseCredentialData(t.ProviderData)
	if err != nil {
		return provider.ImportResult{}, err
	}
	models, err := p.Models(ctx, sender, provider.Account{Base: ResponsesBase, Credential: provider.Credential{Kind: "oauth", Token: *t.Access, Data: data}, Settings: in.Settings})
	if err != nil {
		return provider.ImportResult{}, err
	}
	return provider.ImportResult{Tokens: t, Models: models}, nil
}
func (p Provider) importTokens(t provider.Tokens, raw json.RawMessage) (provider.Tokens, error) {
	if t.Access == nil || t.Refresh == nil || *t.Access == "" || *t.Refresh == "" {
		return provider.Tokens{}, provider.ErrInvalid
	}
	if t.ID == nil || *t.ID == "" {
		t.ID = t.Access
	}
	var d CredentialData
	if len(raw) > 0 {
		v, err := p.ParseCredentialData(raw)
		if err != nil {
			return provider.Tokens{}, err
		}
		d = v.(CredentialData)
	}
	return enrich(t, d, false)
}
func enrich(t provider.Tokens, prior CredentialData, refresh bool) (provider.Tokens, error) {
	var err error
	if t.Access != nil {
		t.Expiry, err = expiration(*t.Access)
		if err != nil {
			return provider.Tokens{}, err
		}
	}
	if t.ID == nil {
		return t, nil
	}
	id, err := identityClaims(*t.ID)
	if err != nil || refresh && id.Account == nil && id.User == nil {
		return provider.Tokens{}, errMaintenance
	}
	for _, field := range []struct {
		value **string
		old   string
	}{{&id.Account, prior.AccountID}, {&id.User, prior.UserID}} {
		if field.old == "" {
			continue
		}
		if *field.value != nil && **field.value != field.old {
			return provider.Tokens{}, errMaintenance
		}
		*field.value = &field.old
	}
	if id.Account == nil && id.User == nil {
		return provider.Tokens{}, errMaintenance
	}
	t.Identity = id.Identity
	t.ProviderData, err = json.Marshal(storedData{id.Account, id.User, id.Fedramp})
	return t, err
}

func (p Provider) MergeIdentity(t provider.Tokens) (provider.Tokens, error) {
	d, err := p.ParseCredentialData(t.ProviderData)
	if err != nil {
		return provider.Tokens{}, err
	}
	t.ProviderData, err = json.Marshal(storedData{t.Identity.Account, t.Identity.User, d.(CredentialData).Fedramp})
	return t, err
}
