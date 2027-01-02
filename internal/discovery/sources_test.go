package discovery

import (
	"maps"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/billing"
)

func TestVercelAdapter(t *testing.T) {
	raw := []byte(`{"data":[
		{"id":"openai/gpt-image-2","name":"GPT Image 2","owned_by":"openai","type":"image","pricing":{"input":"0.000005","output":"0.00003","input_cache_read":"0.00000125"}},
		{"id":"openai/gpt-live-1","name":"GPT Live 1","owned_by":"openai","type":"realtime","pricing":{"realtime_session_duration_cost_per_second":"0.0008334"}},
		{"id":"bfl/flux-pro","name":"Flux Pro","owned_by":"bfl","type":"image","pricing":{"image":"0.04"}},
		{"id":"vendor/no-price","name":"No Price","owned_by":"vendor","type":"image","pricing":{}}
	]}`)
	c, err := (vercelAdapter{}).parse(raw, nil, 65536)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.offers) != 3 || c.missing != 1 {
		t.Fatalf("got %d offers, %d missing", len(c.offers), c.missing)
	}
	img := c.offers[key{"openai", "gpt-image-2"}].fields
	if img["billing_mode"] != billing.ModeToken || img["input_unit_price"] != "5" || img["output_unit_price"] != "30" || img["cached_input_unit_price"] != "1.25" {
		t.Fatalf("unexpected gpt-image-2: %+v", img)
	}
	live := c.offers[key{"openai", "gpt-live-1"}].fields
	if live["billing_mode"] != billing.ModePerSecond || live["flat_unit_price"] != "0.0008334" {
		t.Fatalf("unexpected gpt-live-1: %+v", live)
	}
	flux := c.offers[key{"bfl", "flux-pro"}].fields
	if flux["billing_mode"] != billing.ModePerImage || flux["flat_unit_price"] != "0.04" {
		t.Fatalf("unexpected flux-pro: %+v", flux)
	}
}

func TestLiteLLMAdapter(t *testing.T) {
	raw := []byte(`{
		"sample_spec":{"litellm_provider":"openai"},
		"gpt-image-2":{"litellm_provider":"openai","mode":"image_generation","input_cost_per_token":5e-6,"output_cost_per_image_token":3e-5,"cache_read_input_token_cost":1.25e-6},
		"dall-e-3":{"litellm_provider":"openai","mode":"image_generation","output_cost_per_image":0.04},
		"gpt-4o-mini-tts":{"litellm_provider":"openai","mode":"audio_speech","output_cost_per_second":0.00025},
		"text-embedding-3-small":{"litellm_provider":"openai","mode":"embedding","input_cost_per_token":2e-8}
	}`)
	c, err := (litellmAdapter{}).parse(raw, []string{"openai"}, 65536)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.offers) != 4 {
		t.Fatalf("expected 4 offers, got %d (missing=%d invalid=%d)", len(c.offers), c.missing, c.invalid)
	}
	img2 := c.offers[key{"openai", "gpt-image-2"}].fields
	if img2["billing_mode"] != billing.ModeToken || img2["input_unit_price"] != "5" || img2["output_unit_price"] != "30" {
		t.Fatalf("unexpected gpt-image-2: %+v", img2)
	}
	dalle := c.offers[key{"openai", "dall-e-3"}].fields
	if dalle["billing_mode"] != billing.ModePerImage || dalle["flat_unit_price"] != "0.04" {
		t.Fatalf("unexpected dall-e-3: %+v", dalle)
	}
	tts := c.offers[key{"openai", "gpt-4o-mini-tts"}].fields
	if tts["billing_mode"] != billing.ModePerSecond || tts["flat_unit_price"] != "0.00025" {
		t.Fatalf("unexpected tts: %+v", tts)
	}
	emb := c.offers[key{"openai", "text-embedding-3-small"}].fields
	if emb["billing_mode"] != billing.ModeToken || emb["input_unit_price"] != "0.02" || emb["output_unit_price"] != "0" {
		t.Fatalf("unexpected embedding: %+v", emb)
	}
}

func TestLiteLLMImageUnitPrices(t *testing.T) {
	raw := []byte(`{
		"low/1024-x-1024/gpt-image-1.5":{"litellm_provider":"openai","mode":"image_generation","input_cost_per_image":0.009},
		"gemini-3-pro-image":{"litellm_provider":"vertex_ai-language-models","mode":"image_generation","input_cost_per_image":0.0011,"output_cost_per_image":0.134}
	}`)
	c, err := (litellmAdapter{}).parse(raw, nil, 65536)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[key]string{
		{"openai", "low/1024-x-1024/gpt-image-1.5"}:         "0.009",
		{"vertex_ai-language-models", "gemini-3-pro-image"}: "0.134",
	} {
		if f := c.offers[k].fields; f["billing_mode"] != billing.ModePerImage || f["flat_unit_price"] != want {
			t.Fatalf("%v: got %+v, want %s per image", k, f, want)
		}
	}
}

func TestSourceContextPrices(t *testing.T) {
	for _, tc := range []struct {
		name, source, raw string
	}{
		{"vercel", SourceVercel, `{"data":[{"id":"p/m","pricing":{
			"input":"0.000003","output":"0.000015","input_cache_read":"0.0000003","input_cache_write":"0.00000375",
			"input_tiers":[{"cost":"0.000003","min":0,"max":200001},{"cost":"0.000006","min":200001}],
			"output_tiers":[{"cost":"0.000015","max":200001},{"cost":"0.0000225","min":200001}],
			"input_cache_read_tiers":[{"cost":"0.0000006","min":200001}],
			"input_cache_write_tiers":[{"cost":"0.00000375","min":0,"max":200001},{"cost":"0.0000075","min":200001}]
		}}]}`},
		{"litellm-thresholds", SourceLiteLLM, `{"m":{"litellm_provider":"p",
			"input_cost_per_token":3e-6,"output_cost_per_token":15e-6,"cache_read_input_token_cost":3e-7,"cache_creation_input_token_cost":3.75e-6,
			"input_cost_per_token_above_200k_tokens":6e-6,"output_cost_per_token_above_200k_tokens":22.5e-6,
			"cache_read_input_token_cost_above_200k_tokens":6e-7,"cache_creation_input_token_cost_above_200k_tokens":7.5e-6,
			"input_cost_per_token_above_200k_tokens_priority":9e-6,"cache_creation_input_token_cost_above_1hr_above_200k_tokens":12e-6
		}}`},
		{"litellm-ranges", SourceLiteLLM, `{"m":{"litellm_provider":"p",
			"input_cost_per_token":3e-6,"output_cost_per_token":15e-6,"cache_read_input_token_cost":3e-7,"cache_creation_input_token_cost":3.75e-6,
			"tiered_pricing":[
				{"range":[0,200000],"input_cost_per_token":3e-6,"output_cost_per_token":15e-6,"cache_read_input_token_cost":3e-7,"cache_creation_input_token_cost":3.75e-6},
				{"range":[200000,500000],"input_cost_per_token":6e-6,"output_cost_per_token":22.5e-6,"cache_read_input_token_cost":6e-7,"cache_creation_input_token_cost":7.5e-6}]
		}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := adapters[tc.source].parse([]byte(tc.raw), nil, 65536)
			if err != nil || len(c.offers) != 1 {
				t.Fatal(c, err)
			}
			f := c.offers[key{"p", "m"}].fields
			if f["input_unit_price"] != "3" || f["cache_write_unit_price"] != "3.75" {
				t.Fatal(f)
			}
			tiers := f["advanced_billing"].(object)["long_context_tiers"].([]object)
			want := object{"input_tokens_threshold": int64(200001), "input_unit_price": "6", "cached_input_unit_price": "0.6", "cache_write_unit_price": "7.5", "output_unit_price": "22.5"}
			if len(tiers) != 1 || !maps.Equal(tiers[0], want) {
				t.Fatal(tiers)
			}
		})
	}
}

func TestLiteLLMSparseContextPrices(t *testing.T) {
	raw := []byte(`{"m":{"litellm_provider":"xai","input_cost_per_token":3e-6,"output_cost_per_token":15e-6,"cache_read_input_token_cost":3e-7,
		"output_cost_per_token_above_256k_tokens":22.5e-6,"input_cost_per_token_above_128k_tokens":6e-6}}`)
	c, err := (litellmAdapter{}).parse(raw, nil, 65536)
	if err != nil || len(c.offers) != 1 {
		t.Fatal(c, err)
	}
	tiers := c.offers[key{"xai", "m"}].fields["advanced_billing"].(object)["long_context_tiers"].([]object)
	if len(tiers) != 2 || tiers[0]["input_tokens_threshold"] != int64(128000) || tiers[0]["output_unit_price"] != "15" || tiers[1]["input_tokens_threshold"] != int64(256000) || tiers[1]["input_unit_price"] != "6" || tiers[1]["cached_input_unit_price"] != "0.3" || tiers[1]["output_unit_price"] != "22.5" {
		t.Fatal(tiers)
	}
}

func TestRejectAmbiguousSourceRates(t *testing.T) {
	for _, tc := range []struct{ source, raw string }{
		{SourceVercel, `{"data":[{"id":"p/m","pricing":{"input":"0.000001","output":"0.000002","input_tiers":[{"min":0,"max":100,"cost":"0.000001"},{"min":99,"cost":"0.000002"}]}}]}`},
		{SourceVercel, `{"data":[{"id":"p/m","pricing":{"image":"0.00000000000001"}}]}`},
		{SourceLiteLLM, `{"m":{"mode":"image_generation","output_cost_per_image":-1,"input_cost_per_image":0.01,"input_cost_per_token":1e-6,"output_cost_per_token":2e-6}}`},
		{SourceLiteLLM, `{"m":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"input_cost_per_token_above_200k_tokens":-1}}`},
		{SourceLiteLLM, `{"m":{"input_cost_per_token":1e-6,"output_cost_per_token":2e-6,"input_cost_per_token_above_200k_tokens":3e-6,"input_cost_per_token_above_200000_tokens":4e-6}}`},
	} {
		c, err := adapters[tc.source].parse([]byte(tc.raw), nil, 65536)
		if err != nil || len(c.offers) != 0 || c.invalid != 1 {
			t.Fatal(c, err)
		}
	}
}

func TestSyncRebasesOnlyRetainedContextPrices(t *testing.T) {
	local := localPrice{version: "v", unit: 1000, advanced: []byte(`{
		"long_context_tiers":[{"input_tokens_threshold":100,"input_unit_price":"0.004","cached_input_unit_price":"0.001","cache_write_unit_price":"0.005"}],
		"service_tiers":[{"id":"priority","multiplier":"1.5","enabled":false}],
		"request_multipliers":[{"json_pointer":"/batch","value":true,"multiplier":"0.5"}]
	}`)}
	adv := emptyAdvanced()
	o := offer{fields: tokenOfferFields("3e-6", nil, nil, "15e-6")}
	o.fields["advanced_billing"] = adv
	p := o.syncFields(local)["advanced_billing"].(object)
	tier := p["long_context_tiers"].([]any)[0].(object)
	if tier["input_unit_price"] != "4" || tier["cached_input_unit_price"] != "1" || tier["cache_write_unit_price"] != "5" || tier["output_unit_price"] != nil {
		t.Fatal(tier)
	}
	local.unit = 3
	if o.syncFields(local) != nil {
		t.Fatal("inexact local tier conversion")
	}
	adv["long_context_tiers"] = []object{{"input_tokens_threshold": int64(200), "input_unit_price": "6", "cached_input_unit_price": "1", "cache_write_unit_price": "7.5"}}
	adv["service_tiers"] = []object{{"id": "priority", "multiplier": "2"}}
	p = o.syncFields(local)["advanced_billing"].(object)
	service := p["service_tiers"].([]any)[0].(object)
	if p["long_context_tiers"].([]object)[0]["input_unit_price"] != "6" || service["enabled"] != false || service["multiplier"] != "2" || len(p["request_multipliers"].([]any)) != 1 {
		t.Fatal(p)
	}
}
