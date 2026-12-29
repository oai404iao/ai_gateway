package providertest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func TestOpaqueSubscription(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code_verifier") != "verify" || r.FormValue("code") != "fixture" {
			t.Error("invalid exchange")
		}
		fmt.Fprint(w, `{"access_token":"opaque","refresh_token":"rotated","expires_in":3600,"workspace_id":"org"}`)
	})
	mux.HandleFunc("GET /usage", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-ID") != "org" || r.Header.Get("Authorization") != "Bearer opaque" {
			t.Error("wrong quota identity")
		}
		fmt.Fprint(w, `{"allowed":true}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	entry, _ := Registry(srv.URL).Lookup(Kind)
	p := entry.Provider()
	s := srv.Client().Transport
	tokens, err := p.(provider.OAuth).Exchange(t.Context(), s, "fixture", "verify", nil)
	if err != nil || tokens.ID != nil || tokens.Expiry == nil || time.Until(*tokens.Expiry) < 59*time.Minute {
		t.Fatalf("opaque exchange: %v", err)
	}
	data, err := provider.ParseCredentialData(p, tokens.ProviderData)
	if err != nil {
		t.Fatal(err)
	}
	c := provider.Credential{Kind: "oauth", Token: *tokens.Access, Data: data}
	req, err := p.Prepare(t.Context(), provider.Input{Base: srv.URL, Credential: c, Operation: "responses", Headers: http.Header{"X-Workspace-Id": {"spoof"}}})
	if err != nil || req.Header.Get("X-Workspace-ID") != "org" || req.Header.Get("Authorization") != "Bearer opaque" {
		t.Fatalf("forward identity: %v", err)
	}
	raw, err := p.(provider.QuotaReader).Usage(t.Context(), s, provider.Account{Credential: c})
	if err != nil || len(raw.Funding) != 1 || raw.Funding[0].Availability != "available" {
		t.Fatalf("quota: %+v %v", raw, err)
	}
}

func TestExplicitFundingObservation(t *testing.T) {
	h := http.Header{"X-Test-Funding-Source": {"extra_credits"}, "X-Test-Credits-Cost": {"0.000000000000000123"}, "X-Test-Credits-Unit": {"workspace"}}
	got := provider.ObserveFunding(Provider{}, h, upstream.Facts{})
	if got.Source != "extra_credits" || got.CreditsCost != "0.000000000000000123" || got.CreditsUnit != "workspace" {
		t.Fatalf("lost reported funding: %+v", got)
	}
}
