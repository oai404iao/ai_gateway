package discovery

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/billing"
)

const (
	SourceModelsDev = "models.dev"
	SourceVercel    = "vercel"
	SourceLiteLLM   = "litellm"
)

type sourceAdapter interface {
	id() string
	url(cfg config) string
	parse(raw []byte, ids []string, maxMeta int) (catalog, error)
}

var adapters = map[string]sourceAdapter{
	SourceModelsDev: modelsDevAdapter{},
	SourceVercel:    vercelAdapter{},
	SourceLiteLLM:   litellmAdapter{},
}

func resolveAdapter(source string) (sourceAdapter, bool) {
	if source == "" {
		source = SourceModelsDev
	}
	a, ok := adapters[source]
	return a, ok
}

func cleanDecimal(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	s = strings.TrimLeft(s, "0")
	if s == "" || s[0] == '.' {
		s = "0" + s
	}
	return s
}

func normalizeDecimal(raw any) (string, bool) {
	if raw == nil {
		return "", false
	}
	s := strings.TrimSpace(fmt.Sprint(raw))
	if s == "" || strings.HasPrefix(s, "-") {
		return "", false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() < 0 {
		return "", false
	}
	out := cleanDecimal(r.FloatString(12))
	if !number.MatchString(out) {
		return "", false
	}
	return out, true
}

func scalePerMillion(raw any) (string, bool) {
	if raw == nil {
		return "", false
	}
	s := strings.TrimSpace(fmt.Sprint(raw))
	if s == "" || strings.HasPrefix(s, "-") {
		return "", false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() < 0 {
		return "", false
	}
	r.Mul(r, big.NewRat(1_000_000, 1))
	out := cleanDecimal(r.FloatString(12))
	if !number.MatchString(out) {
		return "", false
	}
	return out, true
}

func emptyAdvanced() object {
	return object{"service_tiers": []object{}, "long_context_tiers": []object{}, "request_multipliers": []any{}, "time_multipliers": []any{}}
}

func flatOfferFields(mode, flatPrice string) object {
	return object{
		"billing_mode":            mode,
		"flat_unit_price":         flatPrice,
		"input_unit_price":        "0",
		"cached_input_unit_price": "0",
		"cache_write_unit_price":  "0",
		"output_unit_price":       "0",
	}
}

func tokenOfferFields(in, cached, cacheWrite, out string) object {
	return object{
		"billing_mode":            billing.ModeToken,
		"flat_unit_price":         "0",
		"input_unit_price":        in,
		"cached_input_unit_price": cached,
		"cache_write_unit_price":  cacheWrite,
		"output_unit_price":       out,
	}
}

func addOffer(c *catalog, source, provID, provLabel, modelID, display string, fields, adv, rawModel object, maxMeta int) {
	k := key{provID, modelID}
	if provID == "" || len(provID) > 200 || provLabel == "" || len(provLabel) > 200 || modelID == "" || len(modelID) > 300 || display == "" || len(display) > 300 || c.offers[k].fields != nil {
		c.invalid++
		return
	}
	payload := object{"source": source, "provider_id": provID, "provider_name": provLabel, "model": rawModel}
	if len(encode(payload)) > maxMeta {
		c.large++
		return
	}
	fields["source"] = source
	fields["model_id"] = modelID
	fields["display_name"] = display
	fields["provider_id"] = provID
	fields["provider_name"] = provLabel
	fields["advanced_billing"] = adv
	c.offers[k] = offer{fields, payload}
}

// --- models.dev adapter ---

type modelsDevAdapter struct{}

func (modelsDevAdapter) id() string            { return SourceModelsDev }
func (modelsDevAdapter) url(cfg config) string { return cfg.Sync.URL }
func (modelsDevAdapter) parse(raw []byte, ids []string, maxMeta int) (catalog, error) {
	c := catalog{offers: map[key]offer{}}
	var doc object
	if !decode(raw, &doc) || doc == nil {
		return c, ErrUpstream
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
			if m == nil {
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
			p["billing_mode"] = billing.ModeToken
			p["flat_unit_price"] = "0"
			a := advanced(m, p)
			if a == nil {
				c.invalid++
				continue
			}
			addOffer(&c, SourceModelsDev, id, label, model, display, p, a, m, maxMeta)
		}
	}
	return c, nil
}

// --- Vercel AI Gateway adapter ---

type vercelAdapter struct{}

func (vercelAdapter) id() string            { return SourceVercel }
func (vercelAdapter) url(cfg config) string { return cfg.Sync.VercelURL }
func (vercelAdapter) parse(raw []byte, ids []string, maxMeta int) (catalog, error) {
	c := catalog{offers: map[key]offer{}}
	var doc object
	if !decode(raw, &doc) || doc == nil {
		return c, ErrUpstream
	}
	list, ok := doc["data"].([]any)
	if !ok {
		return c, ErrUpstream
	}
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	for _, item := range list {
		m, ok := item.(object)
		if !ok {
			c.invalid++
			continue
		}
		fullID := text(m, "id", "")
		provID, modelID, hasSlash := strings.Cut(fullID, "/")
		if !hasSlash {
			provID = text(m, "owned_by", "vercel")
			modelID = fullID
		}
		if len(ids) > 0 && !selected[provID] {
			continue
		}
		display := text(m, "name", modelID)
		provLabel := text(m, "owned_by", provID)
		pricing := nested(m, "pricing")
		if len(pricing) == 0 {
			c.missing++
			continue
		}
		var fields object
		switch {
		case pricing["input"] != nil && pricing["output"] != nil:
			in, ok1 := scalePerMillion(pricing["input"])
			out, ok2 := scalePerMillion(pricing["output"])
			cached := "0"
			if pricing["input_cache_read"] != nil {
				var ok3 bool
				cached, ok3 = scalePerMillion(pricing["input_cache_read"])
				if !ok3 {
					c.invalid++
					continue
				}
			}
			cacheWrite := "0"
			if pricing["input_cache_write"] != nil {
				var ok4 bool
				cacheWrite, ok4 = scalePerMillion(pricing["input_cache_write"])
				if !ok4 {
					c.invalid++
					continue
				}
			}
			if !ok1 || !ok2 {
				c.invalid++
				continue
			}
			fields = tokenOfferFields(in, cached, cacheWrite, out)
		case pricing["image"] != nil:
			flat, ok := normalizeDecimal(pricing["image"])
			if !ok {
				c.invalid++
				continue
			}
			fields = flatOfferFields(billing.ModePerImage, flat)
		case pricing["realtime_session_duration_cost_per_second"] != nil || pricing["transcription_duration_cost_per_second"] != nil || pricing["video_cost_per_second"] != nil || pricing["cost_per_second"] != nil:
			rawRate := pricing["realtime_session_duration_cost_per_second"]
			if rawRate == nil {
				rawRate = pricing["transcription_duration_cost_per_second"]
			}
			if rawRate == nil {
				rawRate = pricing["video_cost_per_second"]
			}
			if rawRate == nil {
				rawRate = pricing["cost_per_second"]
			}
			flat, ok := normalizeDecimal(rawRate)
			if !ok {
				c.invalid++
				continue
			}
			fields = flatOfferFields(billing.ModePerSecond, flat)
		case pricing["request"] != nil:
			flat, ok := normalizeDecimal(pricing["request"])
			if !ok {
				c.invalid++
				continue
			}
			fields = flatOfferFields(billing.ModePerRequest, flat)
		default:
			c.missing++
			continue
		}
		addOffer(&c, SourceVercel, provID, provLabel, modelID, display, fields, emptyAdvanced(), m, maxMeta)
	}
	return c, nil
}

// --- LiteLLM adapter ---

type litellmAdapter struct{}

func (litellmAdapter) id() string            { return SourceLiteLLM }
func (litellmAdapter) url(cfg config) string { return cfg.Sync.LiteLLMURL }
func (litellmAdapter) parse(raw []byte, ids []string, maxMeta int) (catalog, error) {
	c := catalog{offers: map[key]offer{}}
	var doc object
	if !decode(raw, &doc) || doc == nil {
		return c, ErrUpstream
	}
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	for _, modelID := range slices.Sorted(maps.Keys(doc)) {
		if modelID == "sample_spec" {
			continue
		}
		m, ok := doc[modelID].(object)
		if !ok {
			c.invalid++
			continue
		}
		provID := text(m, "litellm_provider", "")
		if provID == "" {
			if p, _, ok := strings.Cut(modelID, "/"); ok {
				provID = p
			} else {
				provID = "unknown"
			}
		}
		if len(ids) > 0 && !selected[provID] {
			continue
		}
		mode := text(m, "mode", "chat")
		var fields object
		switch mode {
		case "image_generation", "image_edit":
			if m["output_cost_per_image"] != nil || m["input_cost_per_image"] != nil {
				rawRate := m["output_cost_per_image"]
				if rawRate == nil {
					rawRate = m["input_cost_per_image"]
				}
				flat, ok := normalizeDecimal(rawRate)
				if !ok {
					c.invalid++
					continue
				}
				fields = flatOfferFields(billing.ModePerImage, flat)
			} else if m["input_cost_per_token"] != nil && (m["output_cost_per_image_token"] != nil || m["output_cost_per_token"] != nil) {
				outRaw := m["output_cost_per_image_token"]
				if outRaw == nil {
					outRaw = m["output_cost_per_token"]
				}
				in, ok1 := scalePerMillion(m["input_cost_per_token"])
				out, ok2 := scalePerMillion(outRaw)
				cached := "0"
				if m["cache_read_input_token_cost"] != nil {
					var ok3 bool
					cached, ok3 = scalePerMillion(m["cache_read_input_token_cost"])
					if !ok3 {
						c.invalid++
						continue
					}
				}
				if !ok1 || !ok2 {
					c.invalid++
					continue
				}
				fields = tokenOfferFields(in, cached, "0", out)
			} else {
				c.missing++
				continue
			}
		case "video_generation", "audio_transcription", "audio_speech", "realtime":
			if m["output_cost_per_second"] != nil || m["input_cost_per_second"] != nil {
				rawRate := m["output_cost_per_second"]
				if rawRate == nil {
					rawRate = m["input_cost_per_second"]
				}
				flat, ok := normalizeDecimal(rawRate)
				if !ok {
					c.invalid++
					continue
				}
				fields = flatOfferFields(billing.ModePerSecond, flat)
			} else if m["input_cost_per_token"] != nil && m["output_cost_per_token"] != nil {
				in, ok1 := scalePerMillion(m["input_cost_per_token"])
				out, ok2 := scalePerMillion(m["output_cost_per_token"])
				if !ok1 || !ok2 {
					c.invalid++
					continue
				}
				fields = tokenOfferFields(in, "0", "0", out)
			} else {
				c.missing++
				continue
			}
		case "embedding", "rerank":
			if m["input_cost_per_token"] != nil {
				in, ok := scalePerMillion(m["input_cost_per_token"])
				if !ok {
					c.invalid++
					continue
				}
				fields = tokenOfferFields(in, "0", "0", "0")
			} else if m["input_cost_per_query"] != nil {
				flat, ok := normalizeDecimal(m["input_cost_per_query"])
				if !ok {
					c.invalid++
					continue
				}
				fields = flatOfferFields(billing.ModePerRequest, flat)
			} else {
				c.missing++
				continue
			}
		default:
			if m["input_cost_per_token"] == nil || m["output_cost_per_token"] == nil {
				c.missing++
				continue
			}
			in, ok1 := scalePerMillion(m["input_cost_per_token"])
			out, ok2 := scalePerMillion(m["output_cost_per_token"])
			cached := "0"
			if m["cache_read_input_token_cost"] != nil {
				var ok3 bool
				cached, ok3 = scalePerMillion(m["cache_read_input_token_cost"])
				if !ok3 {
					c.invalid++
					continue
				}
			}
			cacheWrite := "0"
			if m["cache_creation_input_token_cost"] != nil {
				var ok4 bool
				cacheWrite, ok4 = scalePerMillion(m["cache_creation_input_token_cost"])
				if !ok4 {
					c.invalid++
					continue
				}
			}
			if !ok1 || !ok2 {
				c.invalid++
				continue
			}
			fields = tokenOfferFields(in, cached, cacheWrite, out)
		}
		addOffer(&c, SourceLiteLLM, provID, provID, modelID, modelID, fields, emptyAdvanced(), m, maxMeta)
	}
	return c, nil
}
