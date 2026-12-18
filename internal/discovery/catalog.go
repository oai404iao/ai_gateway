package discovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
)

var ErrConflict = errors.New("catalog preview changed")
var ErrInvalid = errors.New("invalid selection or configuration")
var unavailable = errors.New("model request failed")

type object = map[string]any
type selection struct {
	Provider string `json:"provider_id"`
	Model    string `json:"model_id"`
	Token    string `json:"preview_token"`
}
type config struct {
	Sync struct {
		URL      string `json:"api_url"`
		Timeout  int    `json:"request_timeout_seconds"`
		Size     int    `json:"max_response_bytes"`
		Metadata int    `json:"max_model_metadata_bytes"`
		Limit    int    `json:"max_selections"`
	} `json:"models_sync"`
}

func load(ctx context.Context, db *sql.DB) (config, error) {
	var cfg config
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&raw)
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return cfg, ErrInvalid
	}
	v := cfg.Sync
	u, e := url.Parse(v.URL)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || v.Timeout < 1 || v.Timeout > 300 || v.Metadata < 1 || v.Metadata > 1<<24 || v.Size < 1 || v.Size > 1<<27 || v.Limit < 1 || v.Limit > 10000 {
		return cfg, ErrInvalid
	}
	return cfg, nil
}

func encode(v any) []byte { b, _ := json.Marshal(v); return b }
func decode(data []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	return dec.Decode(v) == nil && dec.Decode(new(any)) == io.EOF
}

func get(ctx context.Context, transport http.RoundTripper, dest string, h http.Header, limit int) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, dest, nil)
	if e != nil {
		return nil, ErrInvalid
	}
	req.Header = h
	res, e := transport.RoundTrip(req)
	if e != nil {
		return nil, unavailable
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, unavailable
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if e != nil || len(b) > limit {
		return nil, unavailable
	}
	return b, nil
}

func nested(m object, keys ...string) object {
	for _, k := range keys {
		m, _ = m[k].(object)
	}
	return m
}

func text(m object, k, fallback string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return fallback
}

var number = regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,12})?$`)
var tierID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var hash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var columns = []string{"input_unit_price", "cached_input_unit_price", "cache_write_unit_price", "output_unit_price"}

func prices(m object) object {
	out := object{}
	for i, k := range []string{"input", "cache_read", "cache_write", "output"} {
		n := fmt.Sprint(m[k])
		if (i == 1 || i == 2) && m[k] == nil {
			n = "0"
		}
		if !number.MatchString(n) {
			return nil
		}
		if strings.Contains(n, ".") {
			n = strings.TrimRight(strings.TrimRight(n, "0"), ".")
		}
		n = strings.TrimLeft(n, "0")
		if n == "" || n[0] == '.' {
			n = "0" + n
		}
		out[columns[i]] = n
	}
	return out
}

func ratio(base, mode object) string {
	if mode == nil {
		return ""
	}
	var mult *big.Rat
	for _, key := range columns {
		a, _ := new(big.Rat).SetString(base[key].(string))
		b, _ := new(big.Rat).SetString(mode[key].(string))
		if a.Sign() == 0 {
			if b.Sign() != 0 {
				return ""
			}
			continue
		}
		b.Quo(b, a)
		if b.Sign() == 0 || mult != nil && mult.Cmp(b) != 0 {
			return ""
		}
		mult = b
	}
	if mult == nil {
		return ""
	}
	n := mult.FloatString(12)
	if exact, _ := new(big.Rat).SetString(n); exact.Cmp(mult) != 0 {
		return ""
	}
	return strings.TrimRight(strings.TrimRight(n, "0"), ".")
}

func advanced(m, base object) object {
	cost := nested(m, "cost")
	tiers := []object{}
	if a, exists := cost["tiers"]; exists {
		list, ok := a.([]any)
		if !ok {
			return nil
		}
		for _, v := range list {
			x, _ := v.(object)
			meta := nested(x, "tier")
			size, ok := meta["size"].(json.Number)
			if !ok || text(meta, "type", "context") != "context" {
				return nil
			}
			threshold, err := size.Int64()
			p := prices(x)
			if err != nil || p == nil || threshold <= 0 {
				return nil
			}
			p["input_tokens_threshold"] = threshold
			tiers = append(tiers, p)
		}
	} else if _, ok := cost["context_over_200k"]; ok {
		p := prices(nested(cost, "context_over_200k"))
		if p == nil {
			return nil
		}
		p["input_tokens_threshold"] = int64(200000)
		tiers = append(tiers, p)
	}
	slices.SortFunc(tiers, func(a, b object) int {
		return int(a["input_tokens_threshold"].(int64) - b["input_tokens_threshold"].(int64))
	})
	modes := map[string]string{}
	for _, v := range nested(m, "experimental", "modes") {
		x, _ := v.(object)
		id := strings.ToLower(strings.TrimSpace(text(nested(x, "provider", "body"), "service_tier", "")))
		if !tierID.MatchString(id) {
			continue
		}
		n := ratio(base, prices(nested(x, "cost")))
		if n == "" {
			continue
		}
		if prev, ok := modes[id]; ok && prev != n {
			n = ""
		}
		modes[id] = n
	}
	services := []object{}
	for _, id := range slices.Sorted(maps.Keys(modes)) {
		if n := modes[id]; n != "" {
			services = append(services, object{"id": id, "enabled": true, "multiplier": n, "description": nil})
		}
	}
	a := object{"service_tiers": services, "long_context_tiers": tiers, "request_multipliers": []any{}, "time_multipliers": []any{}}
	if _, e := billing.ParseAdvanced(encode(a)); e != nil {
		return nil
	}
	return a
}

type offer struct{ fields, payload object }

func (o offer) token(local string) string {
	return fmt.Sprintf("%x", sha256.Sum256(encode([]any{"go-sync-v1", o.fields, local})))
}

type key struct{ provider, model string }
type catalog struct {
	offers                  map[key]offer
	missing, invalid, large int
}

func fetch(ctx context.Context, cfg config, ids []string, tr http.RoundTripper) (catalog, error) {
	c := catalog{offers: map[key]offer{}}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Sync.Timeout)*time.Second)
	defer cancel()
	raw, err := get(ctx, tr, cfg.Sync.URL, http.Header{"Accept": {"application/json"}}, cfg.Sync.Size)
	var doc object
	if err != nil || !decode(raw, &doc) || doc == nil {
		return c, unavailable
	}
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		provider := nested(doc, name)
		id := text(provider, "id", name)
		if len(ids) > 0 && !selected[id] {
			continue
		}
		label := text(provider, "name", id)
		models := nested(provider, "models")
		for _, k := range slices.Sorted(maps.Keys(models)) {
			m := nested(models, k)
			model := text(m, "id", k)
			display := text(m, "name", model)
			key := key{id, model}
			if id == "" || len(id) > 200 || label == "" || len(label) > 200 || model == "" || len(model) > 300 || display == "" || len(display) > 300 || m == nil || c.offers[key].fields != nil {
				c.invalid++
				continue
			}
			cost := nested(m, "cost")
			if cost["input"] == nil || cost["output"] == nil {
				c.missing++
				continue
			}
			p := prices(cost)
			if p == nil {
				c.invalid++
				continue
			}
			a := advanced(m, p)
			if a == nil {
				c.invalid++
				continue
			}
			payload := object{"source": "models.dev", "provider_id": id, "provider_name": label, "model": m}
			if len(encode(payload)) > cfg.Sync.Metadata {
				c.large++
				continue
			}
			p["model_id"] = model
			p["display_name"] = display
			p["provider_id"] = id
			p["provider_name"] = label
			p["advanced_billing"] = a
			c.offers[key] = offer{p, payload}
		}
	}
	return c, nil
}

func ResolveNew(ctx context.Context, db *sql.DB, raw json.RawMessage) (json.RawMessage, error) {
	var v selection
	if !decode(raw, &v) || v.Provider == "" || v.Model == "" || !hash.MatchString(v.Token) {
		return nil, ErrInvalid
	}
	cfg, err := load(ctx, db)
	if err != nil {
		return nil, err
	}
	c, err := fetch(ctx, cfg, []string{v.Provider}, catalogTransport)
	if err != nil {
		return nil, err
	}
	o, ok := c.offers[key{v.Provider, v.Model}]
	if !ok || o.token("") != v.Token {
		return nil, ErrConflict
	}
	p := o.fields
	delete(p, "model_id")
	delete(p, "provider_id")
	p["source_model_id"] = v.Model
	p["enabled"] = true
	p["price_unit_tokens"] = 1000000
	p["price_effective_at"] = time.Now().UTC()
	p["source_payload"] = o.payload
	return encode(p), nil
}

var catalogTransport = &http.Transport{DisableCompression: true, IdleConnTimeout: time.Minute}
