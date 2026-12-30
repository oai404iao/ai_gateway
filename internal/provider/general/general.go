package general

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

type Provider struct{}

func (Provider) Descriptor() provider.Descriptor {
	ops := make(map[string]provider.OperationSpec)
	for _, name := range []string{"responses", "responses-ws", "chat_completion", "web_search", "images_generation", "images_edit", "anthropic_messages", "gemini_generate_content"} {
		s := provider.OperationSpec{Credentials: []string{"bearer", "header"}, Anonymous: true, Stream: provider.Optional, Retry: provider.BeforeCommitOnly, Affinity: provider.PreferredAffinity}
		if strings.HasPrefix(name, "images_") {
			s.Retry = provider.NoReplay
		}
		ops[name] = s
	}
	return provider.Descriptor{ID: "general", DisplayName: "General", Operations: ops}
}
func (Provider) Observer(op string, sse bool) upstream.Observation {
	return upstream.NewObserver(op, sse)
}
func headers(h http.Header, c provider.Credential) (http.Header, error) {
	h = h.Clone()
	if h == nil {
		h = make(http.Header)
	}
	for k := range h {
		if strings.EqualFold(k, "Authorization") || c.Kind == "header" && strings.EqualFold(k, c.Header) {
			delete(h, k)
		}
	}
	switch c.Kind {
	case "bearer":
		h.Set("Authorization", "Bearer "+c.Token)
	case "header":
		if !target.ValidHeader(c.Header) {
			return nil, provider.ErrInvalid
		}
		h.Set(c.Header, c.Token)
	case "":
	default:
		return nil, provider.ErrInvalid
	}
	return h, nil
}
func (Provider) Prepare(ctx context.Context, in provider.Input) (*http.Request, error) {
	h, err := headers(in.Headers, in.Credential)
	if err != nil {
		if in.Upload != nil {
			in.Upload.Close()
		}
		return nil, err
	}
	in.Headers = h
	return in.Request(ctx)
}
func (Provider) Models(ctx context.Context, s http.RoundTripper, a provider.Account) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Base+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header, err = headers(a.Headers, a.Credential)
	if err != nil {
		return nil, err
	}
	res, err := s.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, provider.ErrUnavailable
	}
	src, done, err := provider.DecodeResponse(res.Body, res.Header)
	defer done()
	if err != nil {
		return nil, err
	}
	const limit = 2 << 20
	body, err := io.ReadAll(io.LimitReader(src, limit+1))
	var envelope struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err != nil || len(body) > limit || json.Unmarshal(body, &envelope) != nil || envelope.Data == nil || len(envelope.Data) > 10000 {
		return nil, provider.ErrUnavailable
	}
	models := []string{}
	seen := map[string]bool{}
	for _, m := range envelope.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || len(id) > 1024 {
			return nil, provider.ErrUnavailable
		}
		if !seen[id] {
			models = append(models, id)
			seen[id] = true
		}
	}
	return models, nil
}
