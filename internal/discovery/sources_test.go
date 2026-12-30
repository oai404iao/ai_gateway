package discovery

import (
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
