package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

type Identity struct {
	Email, Account, User, Plan *string
}

func (id Identity) MatchesDeclared(declared Identity) bool {
	return (declared.Account == nil || id.Account != nil && *id.Account == strings.TrimSpace(*declared.Account)) &&
		(declared.User == nil || id.User != nil && *id.User == strings.TrimSpace(*declared.User))
}

type CredentialData interface{ CredentialData() }
type Credential struct {
	ID, Kind, Token, Header string
	Data                    CredentialData
}
type CredentialDataParser interface {
	ParseCredentialData(json.RawMessage) (CredentialData, error)
}

func ParseCredentialData(p Provider, raw json.RawMessage) (CredentialData, error) {
	if parser, ok := p.(CredentialDataParser); ok {
		return parser.ParseCredentialData(raw)
	}
	return nil, nil
}

var ErrRefreshInvalid = errors.New("refresh token invalid")
var ErrAccessInvalid = errors.New("access token invalid")

type Tokens struct {
	ID           *string         `json:"id_token"`
	Access       *string         `json:"access_token"`
	Refresh      *string         `json:"refresh_token"`
	Expiry       *time.Time      `json:"-"`
	ProviderData json.RawMessage `json:"-"`
	Identity     Identity        `json:"-"`
}
type OAuth interface {
	AuthorizeURL(challenge, state string, settings json.RawMessage) (string, error)
	Callback(raw string) (code, state string, err error)
	Exchange(context.Context, http.RoundTripper, string, string, json.RawMessage) (Tokens, error)
	Refresh(context.Context, http.RoundTripper, string, Account) (Tokens, error)
}
type Account struct {
	Credential Credential
	Settings   json.RawMessage
	Base       string
	Format     string
	Headers    http.Header
}
type ModelDiscovery interface {
	Models(context.Context, http.RoundTripper, Account) ([]string, error)
}
type ResetResult struct {
	Outcome string `json:"code"`
	Count   int    `json:"windows_reset"`
}
type QuotaReader interface {
	Usage(context.Context, http.RoundTripper, Account) (QuotaSnapshot, error)
}
type QuotaResetter interface {
	Reset(context.Context, http.RoundTripper, Account, string, string) (ResetResult, error)
}
type ImportInput struct {
	Tokens                 Tokens
	ProviderData, Settings json.RawMessage
}
type ImportResult struct {
	Tokens Tokens
	Models []string
}
type CredentialImporter interface {
	Import(context.Context, http.RoundTripper, ImportInput) (ImportResult, error)
}
type SettingsValidator interface {
	ValidateSettings(json.RawMessage) error
	DefaultSettings() json.RawMessage
}

type IdentityMerger interface {
	MergeIdentity(Tokens) (Tokens, error)
}

func MergeIdentity(p Provider, previous Identity, incoming Tokens) (Tokens, error) {
	missing := false
	for _, pair := range []struct {
		old  *string
		next **string
	}{{previous.Account, &incoming.Identity.Account}, {previous.User, &incoming.Identity.User}} {
		if pair.old == nil {
			continue
		}
		if *pair.next != nil && **pair.next != *pair.old {
			return Tokens{}, ErrInvalid
		}
		if *pair.next == nil {
			*pair.next = pair.old
			missing = true
		}
	}
	if !missing {
		return incoming, nil
	}
	merger, ok := p.(IdentityMerger)
	if !ok {
		return Tokens{}, ErrInvalid
	}
	return merger.MergeIdentity(incoming)
}
