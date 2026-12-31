package general

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/protocol"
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
	if provider.IsOperationEndpoint(in.Base, in.Operation) {
		in.Path = ""
	}
	return in.Request(ctx)
}

func (Provider) Models(ctx context.Context, s http.RoundTripper, a provider.Account) ([]string, error) {
	f := protocol.Format(a.Format)
	if f == "" {
		f = protocol.Responses
	}
	if !f.Valid() {
		return nil, provider.ErrInvalid
	}
	models := []string{}
	seen, cursors := map[string]bool{}, map[string]bool{}
	cursor := ""
	const maxPages = 64
	remaining, count := 2<<20, 0
	for range maxPages {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Base+f.ModelsPath(cursor), nil)
		if err != nil {
			return nil, err
		}
		req.Header, err = headers(a.Headers, a.Credential)
		if err != nil {
			return nil, err
		}
		f.DefaultHeaders(req.Header)
		body, err := readModels(s, req, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= len(body)
		page, ok := f.DecodeModels(body)
		count += len(page.IDs)
		if !ok || count > 10000 {
			return nil, provider.ErrUnavailable
		}
		for _, name := range page.IDs {
			id := strings.TrimSpace(name)
			if id == "" || len(id) > 1024 {
				return nil, provider.ErrUnavailable
			}
			if !seen[id] {
				models = append(models, id)
				seen[id] = true
			}
		}
		cursor = page.Next
		if cursor == "" {
			return models, nil
		}
		if len(cursor) > 4096 || cursors[cursor] {
			return nil, provider.ErrUnavailable
		}
		cursors[cursor] = true
	}
	return nil, provider.ErrUnavailable
}

func readModels(s http.RoundTripper, req *http.Request, limit int) ([]byte, error) {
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
	body, err := io.ReadAll(io.LimitReader(src, int64(limit)+1))
	if err != nil || len(body) > limit {
		return nil, provider.ErrUnavailable
	}
	return body, nil
}
