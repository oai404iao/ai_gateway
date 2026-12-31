package upstream

import (
	"bytes"
	"testing"
)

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

func TestMessagesRefusalEOF(t *testing.T) {
	const start = `data: {"type":"message_start","message":{"usage":{"input_tokens":2,"output_tokens":0}}}` + "\n\n"
	const refusal = `data: {"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal"}},"usage":{"output_tokens":0}}` + "\n\n"
	o := NewObserver("anthropic_messages", true)
	o.Push([]byte(start + refusal))
	if f := o.Snapshot(); f.Terminal != "" || f.UsageState != "partial" {
		t.Fatalf("promoted before clean EOF: %+v", f)
	}
	f := o.Finish()
	if f.Terminal != "completed" || f.MissingTerminal || f.UsageState != "final" || f.Usage == nil || *f.Usage != (Usage{InputTokens: 2}) {
		t.Fatalf("explicit zero output: %+v usage=%+v", f, f.Usage)
	}
}

func TestMessagesIncompleteEOF(t *testing.T) {
	const counts = `,"usage":{"input_tokens":2,"output_tokens":3}}` + "\n\n"
	const delta = `data: {"type":"message_delta","delta":`
	const refusal = `{"stop_reason":"refusal","stop_details":{"type":"refusal"}}`
	for _, tc := range []struct{ name, wire string }{
		{"ordinary stop", delta + `{"stop_reason":"end_turn"}` + counts},
		{"reason only", delta + `{"stop_reason":"refusal"}` + counts},
		{"details only", delta + `{"stop_details":{"type":"refusal"}}` + counts},
		{"wrong event", `data: {"type":"content_block_delta","delta":` + refusal + counts},
		{"conflicting event", "event: content_block_delta\n" + delta + refusal + counts},
		{"missing input", delta + refusal + `,"usage":{"output_tokens":3}}`},
		{"subsequent output", delta + refusal + counts + `data: {"type":"content_block_delta","delta":{"text":"more"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fragmented("anthropic_messages", true, tc.wire)
			if !f.MissingTerminal || f.UsageState != "partial" || f.Malformed {
				t.Fatalf("unexpected facts: %+v", f)
			}
		})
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

func TestGeminiCumulativeUsage(t *testing.T) {
	const start = `data: {"candidates":[{"content":{"parts":[{"text":"Hi"}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1,"totalTokenCount":9}}` + "\n\n"
	const stop = `data: {"candidates":[{"finishReason":"STOP"}]}` + "\n\n"
	const final = `data: {"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":62,"thoughtsTokenCount":398,"totalTokenCount":468}}` + "\n\n"
	const more = `data: {"candidates":[{"content":{"parts":[{"text":" more"}]}}]}` + "\n\n"
	const cached = `data: {"usageMetadata":{"promptTokenCount":8,"cachedContentTokenCount":6,"candidatesTokenCount":2}}` + "\n\n"
	for _, tc := range []struct {
		name, wire, state string
		output            int64
	}{
		{"stop marker", start + stop, "final", 1},
		{"usage-only trailer", start + more + stop + final, "final", 460},
		{"uncovered content", start + more + stop, "partial", 1},
		{"execution result", start + `data: {"candidates":[{"content":{"parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"2"}}]},"finishReason":"STOP"}]}`, "partial", 1},
		{"prompt only after output", start + stop + `data: {"usageMetadata":{"promptTokenCount":8}}`, "partial", 0},
		{"prompt only after usage-only output", final + stop + `data: {"usageMetadata":{"promptTokenCount":8}}`, "partial", 0},
		{"cache count missing", cached + stop + final, "partial", 460},
		{"cache count regressed", cached + stop + `data: {"usageMetadata":{"promptTokenCount":8,"cachedContentTokenCount":3,"candidatesTokenCount":3}}`, "partial", 3},
		{"corrected trailer", cached + stop + `data: {"usageMetadata":{"promptTokenCount":8}}` + "\n\n" + cached, "final", 2},
		{"inconsistent total", start + stop + `data: {"usageMetadata":{"promptTokenCount":8,"totalTokenCount":468}}`, "partial", 0},
		{"blocked prompt with omitted zero fields", `data: {"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":8,"totalTokenCount":8}}`, "final", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := NewObserver("gemini_generate_content", true)
			o.Push([]byte(tc.wire))
			if o.Snapshot().UsageState == "final" {
				t.Fatal("promoted before clean EOF")
			}
			f := o.Finish()
			if f.Terminal != "completed" || f.UsageState != tc.state || f.Usage == nil || f.Usage.InputTokens != 8 || f.Usage.OutputTokens != tc.output {
				t.Fatalf("usage %+v, facts %+v", f.Usage, f)
			}
		})
	}
}

func TestImageEventUsage(t *testing.T) {
	const preview = `data: {"type":"image_generation.partial_image","partial_image_index":0,"b64_json":"YWJj","usage":{"input_tokens":16,"output_tokens":1}}` + "\n\n"
	f := fragmented("images_generation", true, preview+`data: {"type":"image_generation.completed","b64_json":"YWJk"}`)
	if f.ImageCount != 1 || f.Terminal != "completed" || f.UsageState != "missing" || f.Usage != nil {
		t.Fatalf("preview supplied final usage: %+v", f)
	}
	for _, usage := range []string{`{"input_tokens":16,"output_tokens":272}`, `{"prompt_tokens":16,"completion_tokens":272,"total_tokens":288}`} {
		f := fragmented("images_generation", true, preview+`data: {"type":"image_generation.completed","b64_json":"YWJk","usage":`+usage+`}`)
		if f.ImageCount != 1 || f.UsageState != "final" || f.Usage == nil || f.Usage.OutputTokens != 272 {
			t.Fatalf("%+v", f)
		}
	}
}

func TestLargeGeminiExecutionResult(t *testing.T) {
	o := NewObserver("gemini_generate_content", true)
	o.Push([]byte(`data: {"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1}}` + "\n\n"))
	o.Push([]byte(`data: {"candidates":[{"content":{"parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"`))
	o.Push(bytes.Repeat([]byte("x"), maxFrame+1))
	o.Push([]byte(`"}}]},"finishReason":"STOP"}]}`))
	f := o.Finish()
	if !f.Output || f.Terminal != "completed" || f.UsageState != "partial" || f.Malformed {
		t.Fatalf("%+v", f)
	}
}

func TestProtocolImageResults(t *testing.T) {
	const output = `{"output":[{"type":"image_generation_call","result":"YWJj"},{"type":"message","content":[]}]}`
	const gemini = `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"YWJj"},"thought":true},{"text":"Here it is"},{"inlineData":{"data":"YWJj","mimeType":"image/png"},"thoughtSignature":"sig"},{"inlineData":{"mimeType":"audio/pcm","data":"YWJj"}}]},"finishReason":"STOP"}]}`
	for _, tc := range []struct {
		op     string
		stream bool
		body   string
		count  int64
	}{
		{"images_generation", false, `{"data":[{"b64_json":"YWJj","revised_prompt":"draw"},{"b64_json":"YWJk"}]}`, 2},
		{"images_edit", false, `{"data":[{"url":"https://example.test/output.png"}]}`, 1},
		{"images_edit", true, `data: {"type":"image_edit.partial_image","partial_image_index":0,"b64_json":"YWJj"}` + "\n\n" + `data: {"type":"image_edit.completed","b64_json":"YWJk"}`, 1},
		{"images_generation", true, `data: {"type":"image_generation.completed","b64_json":"YWJk"}` + "\n\ndata: [DONE]\n\n", 1},
		{"responses", false, output, 1},
		{"responses", true, `data: {"type":"response.output_item.done","item":{"type":"image_generation_call","result":"YWJj"}}` + "\n\n" + `data: {"type":"response.completed","response":` + output + `}`, 1},
		{"gemini_generate_content", false, gemini, 1},
		{"gemini_generate_content", true, "data: " + gemini, 1},
	} {
		t.Run(tc.op, func(t *testing.T) {
			f := fragmented(tc.op, tc.stream, tc.body)
			if f.ImageCount != tc.count || f.Terminal != "completed" || f.Malformed {
				t.Fatalf("%+v", f)
			}
		})
	}
}

func TestLargeGeminiImageProjection(t *testing.T) {
	pad := bytes.Repeat([]byte("a"), maxFrame+1)
	for _, stream := range []bool{false, true} {
		o := NewObserver("gemini_generate_content", stream)
		if stream {
			o.Push([]byte("data: "))
		}
		o.Push([]byte(`{"candidates":[{"content":{"parts":[{"inlineData":{"data":"`))
		o.Push(pad)
		o.Push([]byte(`","mimeType":"image/png"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":41,"totalTokenCount":49}}`))
		f := o.Finish()
		if f.ImageCount != 1 || !f.Output || f.Terminal != "completed" || f.UsageState != "final" || cap(o.json.buf) > 16<<10 {
			t.Fatalf("stream=%v, facts=%+v", stream, f)
		}
	}
}
