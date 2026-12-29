package provider_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
)

type changingDefinition struct {
	codex.Provider
	desc  provider.Descriptor
	reads int
}

func (p *changingDefinition) Descriptor() provider.Descriptor {
	p.reads++
	p.desc.DisplayName = fmt.Sprintf("read %d", p.reads)
	return p.desc
}

func TestRegistrationSnapshot(t *testing.T) {
	p := &changingDefinition{desc: codex.Provider{}.Descriptor()}
	r, err := provider.NewRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	p.desc.Operations["responses"].Credentials[0] = "header"
	delete(p.desc.Targets, provider.Import)
	entry, _ := r.Lookup("codex")
	d := entry.Descriptor()
	d.Operations["responses"].Credentials[0] = "bearer"
	delete(d.Operations, "responses")
	delete(d.Targets, provider.Import)
	s, _ := entry.Operation("responses")
	if !s.Allows("oauth") || entry.Target(provider.Import) != codex.ResponsesBase || entry.Descriptor().DisplayName != "read 1" || p.reads != 1 {
		t.Fatal("registration did not retain the validated snapshot")
	}
	p.desc.Operations["responses"].Credentials[0] = "oauth"
	if _, err := provider.NewRegistry(p); err == nil {
		t.Fatal("missing import target accepted")
	}
	p.desc.Targets[provider.Import] = "http://invalid.test"
	if _, err := provider.NewRegistry(p); err == nil {
		t.Fatal("unsafe import target accepted")
	}
}

type registration struct {
	provider.Provider
	desc provider.Descriptor
}

func (r registration) Descriptor() provider.Descriptor { return r.desc }

func TestInvalidRegistrations(t *testing.T) {
	p := general.Provider{}
	if _, err := provider.NewRegistry(p, p); err == nil {
		t.Fatal("duplicate provider")
	}
	for _, id := range []string{"", "A", "-a", "a.b", strings.Repeat("a", 65)} {
		d := p.Descriptor()
		d.ID = id
		if _, err := provider.NewRegistry(registration{p, d}); err == nil {
			t.Fatalf("accepted id %q", id)
		}
	}
	for name, s := range map[string]provider.OperationSpec{
		"no auth mode":         {Stream: provider.Optional},
		"unknown credential":   {Stream: provider.Optional, Credentials: []string{"codex_oauth"}},
		"duplicate credential": {Stream: provider.Optional, Credentials: []string{"header", "header"}},
		"invalid stream":       {Stream: "sometimes", Anonymous: true},
		"invalid retry":        {Stream: provider.Optional, Anonymous: true, Retry: 2},
		"invalid affinity":     {Stream: provider.Optional, Anonymous: true, Affinity: 2},
	} {
		d := p.Descriptor()
		d.Operations["responses"] = s
		if _, err := provider.NewRegistry(registration{p, d}); err == nil {
			t.Error(name)
		}
	}
	d := p.Descriptor()
	d.Operations["unknown"] = d.Operations["responses"]
	if _, err := provider.NewRegistry(registration{p, d}); err == nil {
		t.Fatal("unknown operation")
	}
	sub := providertest.Provider{}
	if _, err := provider.NewRegistry(registration{sub, sub.Descriptor()}); err == nil {
		t.Fatal("OAuth declared without implementation")
	}
	if _, err := provider.NewRegistry(providertest.Provider{Base: "https://user@example.org"}); err == nil {
		t.Fatal("invalid subscription base")
	}
}

func TestRegistryIsolation(t *testing.T) {
	ctx := provider.WithRegistry(t.Context(), providertest.Registry())
	r := builtin.From(ctx)
	p, ok := r.Lookup(providertest.Kind)
	if !ok {
		t.Fatal("missing test provider")
	}
	_, login := p.Provider().(provider.OAuth)
	_, read := p.Provider().(provider.QuotaReader)
	_, reset := p.Provider().(provider.QuotaResetter)
	_, models := p.Provider().(provider.ModelDiscovery)
	if !login || !read || reset || models {
		t.Fatal("wrong optional interfaces")
	}
	if _, ok = builtin.From(t.Context()).Lookup(providertest.Kind); ok {
		t.Fatal("test registration escaped its context")
	}
	if _, ok = r.Operation(providertest.Kind, "chat_completion"); ok {
		t.Fatal("unexpected operation")
	}
	ds := r.List()
	last := ds[len(ds)-1]
	last.Operations["responses"].Credentials[0] = "header"
	delete(last.Operations, "responses")
	delete(last.Targets, provider.Usage)
	s, _ := r.Operation(providertest.Kind, "responses")
	s.Credentials[0] = "bearer"
	s, ok = r.Operation(providertest.Kind, "responses")
	if !ok || !s.Allows("oauth") || s.Allows("") || s.Allows("bearer") || s.Retry != provider.NoReplay || s.Affinity != provider.StrictAffinity || r.List()[len(ds)-1].Targets[provider.Usage] == "" {
		t.Fatal("registry state mutated")
	}
}

func TestBuiltinPolicies(t *testing.T) {
	for _, c := range []struct {
		kind, op string
		retry    provider.RetryPolicy
		affinity provider.AffinityPolicy
		stream   provider.StreamPolicy
	}{
		{"general", "chat_completion", provider.BeforeCommitOnly, provider.PreferredAffinity, provider.Optional},
		{"general", "responses", provider.BeforeCommitOnly, provider.PreferredAffinity, provider.Optional},
		{"general", "images_generation", provider.NoReplay, provider.PreferredAffinity, provider.Optional},
		{"codex", "responses", provider.NoReplay, provider.StrictAffinity, provider.Required},
		{"codex", "images_edit", provider.NoReplay, provider.StrictAffinity, provider.Forbidden},
		{"codex", "web_search", provider.NoReplay, provider.StrictAffinity, provider.Forbidden},
		{"codex", "responses-ws", provider.BeforeCommitOnly, provider.StrictAffinity, provider.Optional},
	} {
		s, ok := builtin.Default().Operation(c.kind, c.op)
		if !ok || s.Retry != c.retry || s.Affinity != c.affinity || s.Stream != c.stream {
			t.Errorf("%s/%s: %+v", c.kind, c.op, s)
		}
	}
}

type subscription struct {
	providertest.Provider
	desc provider.Descriptor
}

func (s subscription) Descriptor() provider.Descriptor { return s.desc }

func TestRequiredMaintenanceTargets(t *testing.T) {
	s := subscription{desc: providertest.Provider{}.Descriptor()}
	delete(s.desc.Targets, provider.Usage)
	if _, err := provider.NewRegistry(s); err == nil {
		t.Fatal("missing quota target")
	}
	s.desc.Targets[provider.Usage] = "https://subscription.test/../usage"
	if _, err := provider.NewRegistry(s); err == nil {
		t.Fatal("invalid maintenance path")
	}
}

func TestRejectUnusableMaintenanceBase(t *testing.T) {
	for _, base := range []string{"https://subscription.test:443", "https://subscription.test:65536", "https://SUBSCRIPTION.test", "https://subscription.test/a%255c"} {
		s := subscription{desc: providertest.Provider{}.Descriptor()}
		s.desc.Targets[provider.Exchange] = base
		if _, err := provider.NewRegistry(s); err == nil {
			t.Errorf("accepted unusable exchange target %s", base)
		}
	}
}
