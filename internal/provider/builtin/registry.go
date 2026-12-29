package builtin

import (
	"context"
	"encoding/json"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
)

var registry = New()

func New(extra ...provider.Definition) *provider.Registry {
	r, err := provider.NewRegistry(append([]provider.Definition{general.Provider{}, codex.Provider{}}, extra...)...)
	if err != nil {
		panic(err)
	}
	return r
}
func Default() *provider.Registry                 { return registry }
func From(ctx context.Context) *provider.Registry { return registry.From(ctx) }
func WebSocketSettings(p provider.Provider, raw json.RawMessage) json.RawMessage {
	if _, ok := p.(codex.Provider); ok && len(raw) != 0 {
		cfg, err := codex.ParseSettings(raw)
		defaults, _ := codex.ParseSettings(nil)
		if err == nil && cfg == defaults {
			return nil
		}
	}
	return raw
}
