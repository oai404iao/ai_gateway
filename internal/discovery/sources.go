package discovery

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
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

var sourceNumber = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

func scaledRate(raw any, numerator, denominator int64) (string, bool) {
	s := strings.TrimSpace(fmt.Sprint(raw))
	if denominator <= 0 || len(s) > 64 || !sourceNumber.MatchString(s) {
		return "", false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", false
	}
	r.Mul(r, big.NewRat(numerator, denominator))
	out := cleanDecimal(r.FloatString(12))
	exact, ok := new(big.Rat).SetString(out)
	return out, ok && number.MatchString(out) && exact.Cmp(r) == 0
}

func emptyAdvanced() object {
	return object{"service_tiers": []object{}, "long_context_tiers": []object{}, "request_multipliers": []any{}, "time_multipliers": []any{}}
}

func flatOfferFields(mode string, raw any) object {
	flatPrice, ok := scaledRate(raw, 1, 1)
	if !ok {
		return nil
	}
	return object{
		"billing_mode":            mode,
		"flat_unit_price":         flatPrice,
		"input_unit_price":        "0",
		"cached_input_unit_price": "0",
		"cache_write_unit_price":  "0",
		"output_unit_price":       "0",
	}
}

func tokenOfferFields(in, cached, cacheWrite, out any) object {
	fields := object{"billing_mode": billing.ModeToken, "flat_unit_price": "0"}
	for i, raw := range []any{in, cached, cacheWrite, out} {
		if (i == 1 || i == 2) && raw == nil {
			fields[columns[i]] = "0"
			continue
		}
		value, ok := scaledRate(raw, 1_000_000, 1)
		if !ok {
			return nil
		}
		fields[columns[i]] = value
	}
	return fields
}

// A source can change individual rates at different input lengths. Each gateway
// tier instead carries the complete price in effect at its inclusive threshold.
type contextRates map[int64]object

func (r contextRates) set(threshold int64, column string, raw any) bool {
	price, ok := scaledRate(raw, 1_000_000, 1)
	if !ok || r[threshold][column] != nil {
		return false
	}
	if r[threshold] == nil {
		r[threshold] = object{}
	}
	r[threshold][column] = price
	return true
}

func (r contextRates) advanced(base object) object {
	current := object{}
	for _, k := range columns {
		current[k] = base[k]
	}
	tiers := []object{}
	for _, threshold := range slices.Sorted(maps.Keys(r)) {
		if threshold == 0 {
			for k, v := range r[0] {
				if current[k] != v {
					return nil
				}
			}
			continue
		}
		maps.Copy(current, r[threshold])
		current["input_tokens_threshold"] = threshold
		tiers = append(tiers, maps.Clone(current))
	}
	a := emptyAdvanced()
	a["long_context_tiers"] = tiers
	return a
}

func addOffer(c *catalog, source, provID, provLabel, modelID, display string, fields, adv, rawModel object, maxMeta int) {
	k := key{provID, modelID}
	if fields == nil || adv == nil || provID == "" || len(provID) > 200 || provLabel == "" || len(provLabel) > 200 || modelID == "" || len(modelID) > 300 || display == "" || len(display) > 300 || c.offers[k].fields != nil {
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

func vercelAdvanced(pricing, base object) object {
	rates := contextRates{}
	for i, k := range []string{"input_tiers", "input_cache_read_tiers", "input_cache_write_tiers", "output_tiers"} {
		raw, exists := pricing[k]
		if !exists {
			continue
		}
		var bands []struct {
			Min  int64       `json:"min"`
			Max  *int64      `json:"max"`
			Cost json.Number `json:"cost"`
		}
		if !decode(encode(raw), &bands) {
			return nil
		}
		for j, b := range bands {
			if b.Min < 0 || !rates.set(b.Min, columns[i], b.Cost) {
				return nil
			}
			if j+1 < len(bands) {
				if b.Max == nil || *b.Max <= b.Min || *b.Max != bands[j+1].Min {
					return nil
				}
			} else if b.Max != nil {
				return nil
			}
		}
	}
	return rates.advanced(base)
}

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
		adv := emptyAdvanced()
		switch {
		case pricing["input"] != nil && pricing["output"] != nil:
			fields = tokenOfferFields(pricing["input"], pricing["input_cache_read"], pricing["input_cache_write"], pricing["output"])
			adv = vercelAdvanced(pricing, fields)
		case pricing["image"] != nil:
			fields = flatOfferFields(billing.ModePerImage, pricing["image"])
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
			fields = flatOfferFields(billing.ModePerSecond, rawRate)
		case pricing["request"] != nil:
			fields = flatOfferFields(billing.ModePerRequest, pricing["request"])
		default:
			c.missing++
			continue
		}
		addOffer(&c, SourceVercel, provID, provLabel, modelID, display, fields, adv, m, maxMeta)
	}
	return c, nil
}

// --- LiteLLM adapter ---

type litellmAdapter struct{}

var liteRates = []string{"input_cost_per_token", "cache_read_input_token_cost", "cache_creation_input_token_cost", "output_cost_per_token"}
var liteThreshold = regexp.MustCompile(`^([0-9]+)(k?)_tokens$`)

func liteAdvanced(m, base object, provider string) object {
	rates := contextRates{}
	for key, raw := range m {
		field, suffix, found := strings.Cut(key, "_above_")
		if !found || raw == nil {
			continue
		}
		i := slices.Index(liteRates, field)
		parts := liteThreshold.FindStringSubmatch(suffix)
		if i < 0 || parts == nil {
			continue
		}
		n, err := strconv.ParseInt(parts[1], 10, 64)
		scale := int64(1)
		if parts[2] == "k" {
			scale = 1000
		}
		if err != nil || n <= 0 || n > (math.MaxInt64-1)/scale {
			return nil
		}
		threshold := n * scale
		if provider != "xai" {
			threshold++ // LiteLLM's standard *_above_* threshold is exclusive.
		}
		if !rates.set(threshold, columns[i], raw) {
			return nil
		}
	}
	if raw := m["tiered_pricing"]; raw != nil {
		bands, ok := raw.([]any)
		if !ok || len(rates) != 0 {
			return nil
		}
		var start int64
		for _, item := range bands {
			band, _ := item.(object)
			var bounds []int64
			if !decode(encode(band["range"]), &bounds) || len(bounds) != 2 || bounds[0] != start || bounds[1] <= start || band["input_cost_per_token"] == nil || band["output_cost_per_token"] == nil {
				return nil
			}
			threshold := start
			if start > 0 {
				threshold++ // range_start < input_tokens <= range_end.
			}
			for i, k := range liteRates {
				if band[k] != nil && !rates.set(threshold, columns[i], band[k]) {
					return nil
				}
			}
			start = bounds[1]
		}
	}
	return rates.advanced(base)
}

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
				fields = flatOfferFields(billing.ModePerImage, rawRate)
			} else if m["input_cost_per_token"] != nil && (m["output_cost_per_image_token"] != nil || m["output_cost_per_token"] != nil) {
				outRaw := m["output_cost_per_image_token"]
				if outRaw == nil {
					outRaw = m["output_cost_per_token"]
				}
				fields = tokenOfferFields(m["input_cost_per_token"], m["cache_read_input_token_cost"], m["cache_creation_input_token_cost"], outRaw)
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
				fields = flatOfferFields(billing.ModePerSecond, rawRate)
			} else if m["input_cost_per_token"] != nil && m["output_cost_per_token"] != nil {
				fields = tokenOfferFields(m["input_cost_per_token"], m["cache_read_input_token_cost"], m["cache_creation_input_token_cost"], m["output_cost_per_token"])
			} else {
				c.missing++
				continue
			}
		case "embedding", "rerank":
			if m["input_cost_per_token"] != nil {
				fields = tokenOfferFields(m["input_cost_per_token"], m["cache_read_input_token_cost"], m["cache_creation_input_token_cost"], "0")
			} else if m["input_cost_per_query"] != nil {
				fields = flatOfferFields(billing.ModePerRequest, m["input_cost_per_query"])
			} else {
				c.missing++
				continue
			}
		default:
			if m["input_cost_per_token"] == nil || m["output_cost_per_token"] == nil {
				c.missing++
				continue
			}
			fields = tokenOfferFields(m["input_cost_per_token"], m["cache_read_input_token_cost"], m["cache_creation_input_token_cost"], m["output_cost_per_token"])
		}
		adv := emptyAdvanced()
		if fields["billing_mode"] == billing.ModeToken {
			adv = liteAdvanced(m, fields, provID)
		}
		addOffer(&c, SourceLiteLLM, provID, provID, modelID, modelID, fields, adv, m, maxMeta)
	}
	return c, nil
}
