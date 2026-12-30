package maintenance

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func Settings(ctx context.Context, db *sql.DB, kind string) (json.RawMessage, error) {
	p, found := builtin.From(ctx).Lookup(kind)
	if !found {
		return nil, provider.ErrInvalid
	}
	validator, ok := p.Provider().(provider.SettingsValidator)
	var raw []byte
	var schema int
	err := db.QueryRowContext(ctx, `SELECT schema_version,settings_value FROM provider_settings WHERE provider_kind=$1`, kind).Scan(&schema, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		if ok {
			return validator.DefaultSettings(), nil
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !ok || schema != 1 || len(raw) == 0 || validator.ValidateSettings(raw) != nil {
		return nil, provider.ErrInvalid
	}
	return raw, nil
}

type Network struct {
	Socket string
	Send   func(transport.Options, *http.Request) (*http.Response, error)
}

type Sender struct {
	network Network
	options transport.Options
	target  *url.URL
}

func (s *Sender) TransportKind() string { return s.options.Kind }

func (n Network) Open(ctx context.Context, db *sql.DB, p *routing.Proxy, base, override string) (*Sender, error) {
	cfg, err := routing.LoadPolicy(ctx, db)
	if err != nil {
		return nil, err
	}
	return n.OpenWithTimeouts(p, base, cfg.TransportKind(override), time.Duration(cfg.Upstream.Connect)*time.Second, time.Duration(cfg.Upstream.Head)*time.Second)
}

func (n Network) OpenWithTimeouts(p *routing.Proxy, base, kind string, connect, head time.Duration) (*Sender, error) {
	normal, err := target.NormalizeBase(base)
	if err != nil || normal != strings.TrimRight(base, "/") || !transport.ValidKind(kind) {
		return nil, provider.ErrInvalid
	}
	u, err := url.Parse(normal)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, provider.ErrInvalid
	}
	opts := transport.Options{Kind: kind, Socket: n.Socket, PoolScope: "maintenance:" + rand.Text(), Connect: connect, Head: head}
	if p != nil {
		opts.Proxy = proxy.WithCredentials(proxy.Endpoint(p.URL), p.Username, p.Password)
		if opts.Proxy == nil {
			return nil, provider.ErrInvalid
		}
	}
	return &Sender{n, opts, u}, nil
}

func (s *Sender) RoundTrip(r *http.Request) (*http.Response, error) {
	u := r.URL
	if u == nil || u.Opaque != "" || r.RequestURI != "" || !boundPath(u.Path, s.target.Path) || u.Scheme != s.target.Scheme || u.Host != s.target.Host || r.Host != u.Host || u.User != nil || u.Fragment != "" || (r.Method != "POST" && r.Method != "GET") {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, provider.ErrInvalid
	}
	r.GetBody = nil
	if s.network.Send != nil {
		return s.network.Send(s.options, r)
	}
	tr := transport.New(s.options)
	defer tr.CloseIdleConnections()
	return tr.RoundTrip(r)
}

func boundPath(path, base string) bool {
	if strings.ContainsAny(path, `\%`) || path != base && !strings.HasPrefix(path, base+"/") {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}
