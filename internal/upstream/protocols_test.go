package upstream

import "testing"

func TestAnthropicSSEThinkingAndNullCache(t *testing.T) {
	wire := "" +
		"event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-opus-4-6","service_tier":"standard","usage":{"input_tokens":10,"cache_creation_input_tokens":null,"cache_read_input_tokens":null,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	o := NewObserver("anthropic_messages", true)
	o.Push([]byte(wire))
	firstOutputSeen := o.Snapshot().Output
	f := o.Finish()
	if !firstOutputSeen || !f.Output {
		t.Fatalf("expected thinking_delta to count as output: %+v", f)
	}
	if f.Terminal != "completed" || f.MissingTerminal || f.Model != "claude-opus-4-6" || f.ServiceTier != "standard" {
		t.Fatalf("unexpected facts: %+v", f)
	}
	want := Usage{InputTokens: 10, OutputTokens: 12}
	if f.Usage == nil || *f.Usage != want || f.UsageState != "final" || f.UsageInvalid {
		t.Fatalf("unexpected usage: %+v state=%s invalid=%v", f.Usage, f.UsageState, f.UsageInvalid)
	}
}

func TestGeminiNonStreamAndSSE(t *testing.T) {
	nonStream := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":25,"toolUsePromptTokenCount":10,"candidatesTokenCount":30,"thoughtsTokenCount":12,"totalTokenCount":152},"modelVersion":"gemini-2.5-pro-001","serviceTier":"PRIORITY"}`
	f := fragmented("gemini_generate_content", false, nonStream)
	if f.Model != "gemini-2.5-pro-001" || f.ServiceTier != "priority" || !f.Output {
		t.Fatalf("unexpected non-stream gemini facts: %+v", f)
	}
	want := Usage{InputTokens: 110, CachedInputTokens: 25, OutputTokens: 42, ReasoningTokens: 12}
	if f.Usage == nil || *f.Usage != want || f.UsageState != "final" || f.UsageClamped || f.UsageInvalid {
		t.Fatalf("unexpected non-stream gemini usage: %+v facts=%+v", f.Usage, f)
	}

	sseWire := "" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"thinking"}]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":0,"thoughtsTokenCount":5}}` + "\n\n" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"cachedContentTokenCount":10,"candidatesTokenCount":20,"thoughtsTokenCount":5},"modelVersion":"gemini-2.5-flash"}` + "\n\n"
	fs := fragmented("gemini_generate_content", true, sseWire)
	if fs.Terminal != "completed" || fs.MissingTerminal || fs.Model != "gemini-2.5-flash" || !fs.Output {
		t.Fatalf("unexpected sse gemini facts: %+v", fs)
	}
	wantSSE := Usage{InputTokens: 50, CachedInputTokens: 10, OutputTokens: 25, ReasoningTokens: 5}
	if fs.Usage == nil || *fs.Usage != wantSSE || fs.UsageState != "final" {
		t.Fatalf("unexpected sse gemini usage: %+v facts=%+v", fs.Usage, fs)
	}

	blocked := `data: {"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":15}}` + "\n\n"
	fb := fragmented("gemini_generate_content", true, blocked)
	if fb.Terminal != "completed" || fb.MissingTerminal {
		t.Fatalf("expected blockReason to complete gemini stream cleanly: %+v", fb)
	}

	errBody := `{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`
	fe := fragmented("gemini_generate_content", false, errBody)
	if fe.ErrorCode != "RESOURCE_EXHAUSTED" {
		t.Fatalf("expected RESOURCE_EXHAUSTED error code, got %q", fe.ErrorCode)
	}
}
