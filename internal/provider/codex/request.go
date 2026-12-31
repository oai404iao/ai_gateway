package codex

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

type Provider struct{}

//go:embed policy.json
var policyJSON []byte

type policy struct {
	Stream  provider.StreamPolicy
	Replay  bool `json:"replay_before_commit"`
	Headers []string
	Ignore  map[string]struct {
		Accepted []any `json:"accepted_values"`
		Forward  []any `json:"forward_values"`
	}
	Override map[string]any
}

var policies map[string]policy

func init() {
	d := json.NewDecoder(bytes.NewReader(policyJSON))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(&policies); err != nil {
		panic(err)
	}
}

func (p policy) apply(m map[string]any) {
	for k, r := range p.Ignore {
		v, ok := m[k]
		if !ok {
			continue
		}
		eq := func(x any) bool { return reflect.DeepEqual(x, v) }
		if !slices.ContainsFunc(r.Forward, eq) && (r.Accepted == nil || slices.ContainsFunc(r.Accepted, eq)) {
			delete(m, k)
		}
	}
	for k, v := range p.Override {
		m[k] = v
	}
}

func graphic(v string) bool {
	return v != "" && strings.IndexFunc(v, func(r rune) bool { return r < 33 || r > 126 }) < 0
}

func routingHint(m map[string]any, tier string) string {
	model, _ := m["model"].(string)
	if !graphic(model) || strings.ContainsAny(model, ";=") {
		return ""
	}
	hint := "model=" + model
	if m["service_tier"] != nil {
		tier, _ = m["service_tier"].(string)
	} else if tier == "" {
		return hint
	}
	tier = strings.TrimSpace(tier)
	if !graphic(tier) || strings.ContainsAny(tier, ";=") {
		return ""
	}
	return hint + ";tier=" + tier
}

func (Provider) Prepare(ctx context.Context, in provider.Input) (*http.Request, error) {
	return prepare(ctx, in, nil)
}

func prepare(ctx context.Context, in provider.Input, turn *provider.PreparedTurn) (*http.Request, error) {
	upload := in.Upload
	defer func() {
		if upload != nil {
			upload.Close()
		}
	}()
	p, ok := policies[in.Operation]
	data, valid := in.Credential.Data.(CredentialData)
	base, err := url.Parse(in.Base)
	if !ok || !valid || in.Credential.Kind != "oauth" || err != nil || base.Hostname() == "" || base.User != nil || strings.ContainsAny(in.Base, "?#") || base.Scheme != "https" && (base.Scheme != "http" || !net.ParseIP(base.Hostname()).IsLoopback()) || !graphic(in.Credential.Token) {
		return nil, provider.ErrInvalid
	}
	s, err := ParseSettings(in.Settings)
	if err != nil {
		return nil, provider.ErrUnavailable
	}
	id, err := newIdentity(in, s)
	if err != nil {
		return nil, provider.ErrUnavailable
	}
	h := make(http.Header)
	for k, v := range in.Headers {
		if len(v) != 1 {
			return nil, provider.ErrInvalid
		}
		if slices.Contains(p.Headers, strings.ToLower(k)) {
			h.Set(k, v[0])
		}
	}
	h.Set("Authorization", "Bearer "+in.Credential.Token)
	h.Set("User-Agent", s.UserAgent)
	h.Set("Originator", s.Originator)
	h.Set("Version", s.ClientVersion)
	h.Set("Session-Id", id.session)
	h.Set("Thread-Id", id.thread)
	if id.derived || bounded(h.Get("X-Client-Request-Id")) == "" {
		h.Set("X-Client-Request-Id", id.thread)
	}
	if data.AccountID != "" {
		h.Set("ChatGPT-Account-Id", data.AccountID)
	}
	if data.Fedramp {
		h.Set("X-OpenAI-Fedramp", "true")
	}
	headerTurn := parseTurn(h.Get(turnHeader))
	h.Set(windowHeader, id.window)
	if in.Operation != "responses-ws" {
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "application/json")
	}
	if in.Operation != "responses" {
		in.Compression = ""
	}
	var size int64
	switch in.Operation {
	case "responses", "responses-ws", "web_search":
		var m map[string]any
		d := json.NewDecoder(bytes.NewReader(in.Body))
		d.UseNumber()
		if !json.Valid(in.Body) || d.Decode(&m) != nil || m == nil {
			return nil, provider.ErrInvalid
		}
		if in.Operation == "web_search" {
			if m["stream"] == true {
				return nil, provider.ErrInvalid
			}
			in.Path = "/alpha/search"
			break
		}
		if in.Operation == "responses" {
			if m["stream"] != true {
				return nil, provider.ErrInvalid
			}
			h.Set("Accept", "text/event-stream")
		} else if m["type"] != "response.create" {
			return nil, provider.ErrInvalid
		}
		in.Path = "/responses"
		if hint := routingHint(m, in.Headers.Get("OpenAI-Service-Tier")); hint != "" {
			h.Set("X-Codex-Routing-Hint", hint)
		}
		p.apply(m)
		if err = id.normalize(m, headerTurn, in.Operation == "responses-ws"); err != nil {
			return nil, err
		}
		in.Body, err = json.Marshal(m)
		if turn != nil {
			turn.Body = in.Body
			delete(m, "input")
			base := in.Base
			turn.Upgrade = func(ctx context.Context) (*http.Request, error) {
				return upgrade(ctx, turn.HTTP, base, m)
			}
			turn.Create = func(parent string, suffix []byte) ([]byte, error) {
				return create(turn.HTTP.Header, m, parent, suffix)
			}
		}
	case "images_generation", "images_edit":
		turn := bounded(h.Get("x-codex-image-turn-id"))
		if id.derived || turn == "" {
			turn = id.turn
		}
		h.Set("x-codex-image-turn-id", turn)
		if in.Operation == "images_edit" {
			in.Path = "/images/edits"
			if in.Upload == nil {
				return nil, provider.ErrInvalid
			}
			upload = nil
			in.Upload, size, err = imageEdit(ctx, in.Headers.Get("Content-Type"), in.Upload, in.NewEditFile)
		} else {
			in.Path = "/images/generations"
			in.Body, err = imageGeneration(in.Body)
		}
	}
	if err != nil {
		return nil, err
	}
	h.Set(turnHeader, id.metadata(headerTurn, in.Operation != "responses-ws"))
	in.Headers = h
	req, err := in.Request(ctx)
	if err != nil {
		return nil, err
	}
	if size > 0 {
		req.ContentLength = size
	}
	return req, nil
}
func (Provider) Descriptor() provider.Descriptor {
	ops := make(map[string]provider.OperationSpec, len(policies))
	for name, p := range policies {
		s := provider.OperationSpec{Credentials: []string{"oauth"}, Stream: p.Stream}
		if p.Replay {
			s.Retry = provider.BeforeCommitOnly
		}
		ops[name] = s
	}
	return provider.Descriptor{ID: "codex", DisplayName: "Codex", Operations: ops, DefaultBase: ResponsesBase, Targets: map[provider.Purpose]string{
		provider.Exchange: OAuthIssuer + "/oauth", provider.Refresh: OAuthIssuer + "/oauth", provider.Import: ResponsesBase, provider.Models: ResponsesBase, provider.Usage: backend + "/wham", provider.Reset: backend + "/wham",
	}}
}
