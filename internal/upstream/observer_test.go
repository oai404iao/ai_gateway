package upstream

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func fragmented(op string, sse bool, wire string) Facts {
	o := NewObserver(op, sse)
	for _, b := range []byte(wire) {
		o.Push([]byte{b})
	}
	return o.Finish()
}

func TestUsageByOperation(t *testing.T) {
	for _, tc := range []struct {
		operation, wire string
		want            Usage
	}{
		{"chat_completion", `{"usage":{"prompt_tokens":100,"completion_tokens":30,"prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":60,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":20,"cache_creation_tokens":10},"completion_tokens_details":{"reasoning_tokens":8}}}`, Usage{100, 40, 20, 30, 8}},
		{"responses", `{"usage":{"input_tokens":42,"input_tokens_details":{"cached_tokens":14,"cache_creation_tokens":3},"output_tokens":10,"output_tokens_details":{"reasoning_tokens":3}}}`, Usage{42, 14, 3, 10, 3}},
		{"images_generation", `{"data":[{"usage":{"input_tokens":100,"output_tokens":100}}],"usage":{"input_tokens":1,"output_tokens":2}}`, Usage{1, 0, 0, 2, 0}},
		{"images_edit", `{"usage":{"input_tokens":0,"output_tokens":0}}`, Usage{}},
		{"anthropic_messages", `{"usage":{"input_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4,"output_tokens":5}}`, Usage{9, 3, 4, 5, 0}},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			f := fragmented(tc.operation, false, tc.wire)
			if f.Usage == nil || *f.Usage != tc.want || f.UsageClamped || f.UsageInvalid {
				t.Fatalf("facts %+v, usage %+v", f, f.Usage)
			}
		})
	}
}

func TestChatCacheBreakdown(t *testing.T) {
	for _, tc := range []struct {
		counters, state string
		cached          int64
	}{
		{`"prompt_cache_hit_tokens":4`, "final", 4},
		{`"prompt_tokens_details":{"cached_tokens":4}`, "final", 4},
		{`"prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":0`, "partial", 4},
		{`"prompt_tokens_details":{"cached_tokens":4},"prompt_cache_miss_tokens":6`, "final", 4},
		{`"prompt_tokens_details":{"cached_tokens":4},"prompt_cache_miss_tokens":9`, "partial", 4},
		{`"prompt_cache_miss_tokens":6`, "final", 0},
		{`"prompt_cache_miss_tokens":11`, "partial", 0},
	} {
		f := fragmented("chat", false, `{"usage":{"prompt_tokens":10,"completion_tokens":5,`+tc.counters+`}}`)
		if f.UsageState != tc.state || f.Usage == nil || f.Usage.CachedInputTokens != tc.cached {
			t.Errorf("%s: %+v", tc.counters, f)
		}
	}
}

func TestProjection(t *testing.T) {
	o := NewObserver("images_edit", false)
	o.Push([]byte(`{"data":[{"model":"decoy","b64_json":"`))
	o.Push(bytes.Repeat([]byte("x"), 10<<20))
	o.Push([]byte(`"}],"response":{"model":"  Example\/\u0031 "},"service_tier":" Priority ","usage":{"input_tokens":9007199254740993,"output_tokens":1,"service_tier":"standard"}}`))
	f := o.Finish()
	if f.Model != "Example/1" || f.ServiceTier != "priority" || f.Usage == nil || f.Usage.InputTokens != 9007199254740993 || f.ImageCount != 1 {
		t.Fatalf("%+v", f)
	}
	for _, invalid := range []string{`" "`, `null`, `"bad\n"`, `"` + strings.Repeat("界", 301) + `"`} {
		f := fragmented("responses", false, `{"model":`+invalid+`,"service_tier":"AUTO","usage":{"input_tokens":1,"output_tokens":1}}`)
		if f.Model != "" || f.ServiceTier != "" || f.Usage == nil {
			t.Fatalf("%+v", f)
		}
	}
}

func TestSSETerminal(t *testing.T) {
	wire := ": ping\r\nevent: response.completed\r\ndata: {\"usage\":null,\r\ndata: " + `"response":{"model":"snap","service_tier":"default","usage":{"input_tokens":5,"output_tokens":3,"output_tokens_details":{"reasoning_tokens":9}}}}`
	for _, ending := range []string{"", "\n\n", "\r\r", "\r\n\r\ndata: {\"type\":\"error\"}\n\n"} {
		f := fragmented("responses", true, wire+ending)
		if f.Terminal != "completed" || f.MissingTerminal || f.ServiceTier != "default" || f.Model != "snap" || !f.UsageClamped || f.UsageState != "final" || f.Usage == nil || *f.Usage != (Usage{5, 0, 0, 3, 3}) {
			t.Fatalf("%+v", f)
		}
	}
}

func TestSSEUsagePrecedence(t *testing.T) {
	o := NewObserver("chat_completion", true)
	for _, s := range []string{`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`, `{"choices":[{}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`} {
		o.Push([]byte("data: " + s + "\n\n"))
	}
	if u := o.Snapshot().Usage; u == nil || u.InputTokens != 1 {
		t.Fatalf("%+v", u)
	}
	o.Push([]byte("data: " + `{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":6}}` + "\n\ndata: [DONE]\n\n"))
	f := o.Finish()
	if f.Terminal != "completed" || f.Usage == nil || f.Usage.InputTokens != 5 {
		t.Fatalf("%+v", f)
	}
}

func TestInvalidUsageCannotRestorePrevious(t *testing.T) {
	for _, tc := range []struct {
		value, state string
		want         *Usage
	}{
		{`null`, "invalid", nil}, {`[]`, "invalid", nil}, {`"1"`, "invalid", nil}, {`{"input_tokens":1`, "invalid", nil},
		{`{"input_tokens":-1,"output_tokens":0}`, "partial", &Usage{}},
		{`{"input_tokens":1,"output_tokens":2.5}`, "partial", &Usage{InputTokens: 1}},
		{`{"input_tokens":1,"output_tokens":2,"input_tokens_details":true}`, "partial", &Usage{InputTokens: 1, OutputTokens: 2}},
		{`{"input_tokens":4,"output_tokens":1,"input_tokens_details":{"cached_tokens":null}}`, "partial", &Usage{InputTokens: 4, OutputTokens: 1}},
		{`{"input_tokens":9223372036854775808,"output_tokens":0}`, "partial", &Usage{}},
	} {
		invalid := tc.value
		for _, sse := range []bool{false, true} {
			wire := `{"usage":{"input_tokens":2,"output_tokens":2},"usage":` + invalid + `}`
			if sse {
				wire = "data: {\"usage\":{\"input_tokens\":2,\"output_tokens\":2}}\n\nevent: response.completed\ndata: {\"usage\":" + invalid + "}"
			}
			f := fragmented("responses", sse, wire)
			if f.UsageState != tc.state || f.UsageInvalid != (tc.want == nil) || !reflect.DeepEqual(f.Usage, tc.want) {
				t.Errorf("sse=%t value=%s %+v", sse, invalid, f)
			}
		}
	}
}

func TestAnthropicCounters(t *testing.T) {
	o := NewObserver("anthropic_messages", true)
	o.Push([]byte("event: message_start\ndata: " + `{"message":{"usage":{"input_tokens":3,"cache_creation_input_tokens":1,"output_tokens":0,"service_tier":"standard"}}}` + "\n\n"))
	for _, delta := range []string{`{"input_tokens":-1}`, `{"output_tokens":2}`} {
		o.Push([]byte("data: {\"usage\":" + delta + "}\n\n"))
		if f := o.Snapshot(); f.UsageState != "partial" || f.Usage == nil || f.Usage.InputTokens != 0 {
			t.Fatal("stale counters")
		}
	}
	o.Push([]byte("data: " + `{"usage":{"input_tokens":3,"output_tokens":5,"service_tier":"priority"}}` + "\n\nevent: message_stop\n\n"))
	f := o.Finish()
	if f.Terminal != "completed" || f.ServiceTier != "priority" || f.Usage == nil || *f.Usage != (Usage{4, 0, 1, 5, 0}) {
		t.Fatalf("%+v", f)
	}
}

func TestErrors(t *testing.T) {
	o := NewObserver("responses", false)
	o.SetStatus(400)
	o.Push([]byte(`{"error":{"code":"bad\ncode","message":"quota exhausted"},"request_id":"id"}`))
	f := o.Finish()
	if f.ErrorCode != "bad code" || !strings.HasPrefix(f.ErrorSummary, "quota exhausted\n\n{") || !strings.Contains(f.ErrorSummary, "request_id") {
		t.Fatalf("%+v", f)
	}
	f = fragmented("responses", true, "event: response.completed\ndata: "+`{"type":"response.failed","response":{"error":{"type":"server_error","message":"failed"},"usage":{"input_tokens":3,"output_tokens":2}}}`)
	if f.Terminal != "failed" || f.ErrorCode != "server_error" || f.Usage == nil {
		t.Fatalf("%+v", f)
	}
	o = NewObserver("responses", false)
	o.SetStatus(502)
	o.Push(bytes.Repeat([]byte("界"), 20000))
	s := o.Finish().ErrorSummary
	if len(s) > 16384 || !strings.HasSuffix(s, "…") || !utf8.ValidString(s) {
		t.Fatal("summary not bounded")
	}
}

func TestMissingTerminal(t *testing.T) {
	for _, tc := range []struct {
		op      string
		code    int
		missing bool
	}{{"responses", 200, true}, {"anthropic_messages", 200, true}, {"chat_completion", 200, true}, {"images_edit", 200, false}, {"responses", 500, false}} {
		o := NewObserver(tc.op, true)
		o.SetStatus(tc.code)
		o.Push([]byte("data: {}\n\n"))
		if o.Finish().MissingTerminal != tc.missing {
			t.Errorf("%+v", tc)
		}
	}
}

func TestOversizedEvents(t *testing.T) {
	pad := bytes.Repeat([]byte("x"), 8<<20)
	o := NewObserver("responses", true)
	o.Push([]byte(`data: {"type":"response.completed","response":{"output":[{"text":"`))
	o.Push(pad)
	o.Push([]byte(`"}],"model":"snapshot","usage":{"input_tokens":2,"output_tokens":1}}}`))
	f := o.Finish()
	if !f.OversizedSSEFrame || f.Model != "snapshot" || f.Terminal != "completed" || f.Usage == nil {
		t.Fatalf("%+v", f)
	}
	o = NewObserver("chat_completion", true)
	o.Push([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\ndata: {\"content\":\""))
	o.Push(pad)
	o.Push([]byte(`","model":"after","usage":null,"service_tier":"priority"}`))
	f = o.Finish()
	if f.ServiceTier != "" || f.Model != "after" || f.Usage == nil || f.Usage.InputTokens != 1 {
		t.Fatalf("%+v", f)
	}
	o = NewObserver("chat_completion", true)
	o.Push([]byte(`data: {"choices":[{"index":0,"delta":{"server_tool_calls":[{"calls":[{"signature":"`))
	o.Push(pad)
	o.Push([]byte(`"}]}]},"finish_reason":"aborted"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + "\n\ndata: [DONE]\n\n"))
	f = o.Finish()
	if !f.OversizedSSEFrame || f.Terminal != "failed" || f.ErrorCode != "aborted" || f.UsageState != "final" {
		t.Fatalf("large Chat tail: %+v", f)
	}
}

func TestDiagnosticTerminalBoundaries(t *testing.T) {
	const frame = "event: response.completed\r\ndata: {\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}}"
	const stream = "data: {}\r\n\r\n" + frame + "\r\n\r\n"
	for i := 0; i <= len(stream); i++ {
		o := NewObserver("responses", true)
		o.CaptureDiagnostics()
		o.Push([]byte(stream[:i]))
		o.Push([]byte(stream[i:]))
		f := o.Finish()
		if f.TerminalFrame != frame || string(f.RawUsage) != `{"input_tokens":1,"output_tokens":2}` {
			t.Fatalf("split %d: %+v", i, f)
		}
	}
	o := NewObserver("responses", true)
	o.Push([]byte(stream))
	f := o.Finish()
	if f.TerminalFrame != "" || f.RawUsage != nil {
		t.Fatal("diagnostics captured without opt-in")
	}
}

func TestModelRejectionBeforeEOF(t *testing.T) {
	for _, tc := range []struct {
		body  string
		model bool
	}{
		{`{"error":{"code":"model_not_foun`, false},
		{`{"error":{"code":"model_not_found"}`, true},
		{`{"error":{"code":"model_not_found"}}`, true},
	} {
		o := NewObserver("responses", false)
		o.SetStatus(503)
		o.Push([]byte(tc.body))
		if f := o.Snapshot(); f.ModelError != tc.model || f.DisableCode() != "" || f.FailureCode() != "" || f.Terminal != "" || f.Usage != nil {
			t.Errorf("%s: unexpected facts before EOF: %+v", tc.body, f)
		}
	}
}

func TestDisableEvidence(t *testing.T) {
	long := strings.Repeat("x", maxError+1)
	largeError := func(code string) string {
		return `{"error":{"code":` + code + `,"type":"configured","message":"` + long + `"}}`
	}
	for _, tc := range []struct {
		body, code string
		model      bool
	}{
		{largeError(`"short"`), "short", false},
		{largeError(`""`), "configured", false},
		{largeError(`42`), "configured", false},
		{largeError(`{"data":"` + long + `"}`), "configured", false},
		{largeError(`"` + strings.Repeat("x", 100) + `"`), strings.Repeat("x", 100), false},
		{largeError(`"` + strings.Repeat("x", 101) + `"`), "", false},
		{largeError(`"` + long + `"`), "", false},
		{`{"error":{"code":"not_found","type":"model_not_found"}}`, "not_found", true},
		{`{"error":{"code":"model_not_found "}}`, "", true},
		{`{"error":{"code":"model_not_found","message":"` + long, "", true},
		{`{"error":{"code":"configured","message":"` + long, "", false},
		{`{"error":{"message":"` + long + `","type":"model_not_found","code":"not_found"}}`, "not_found", true},
		{`{"error":{"param":"model","message":"` + long + `"}}`, "", true},
		{`{"error":{"code":"configured"},"message":`, "", false},
		{`{"error":{"code":"invalid value: configured"}}`, "", false},
		{`{"error":{"param":"input","code":"configured"}}`, "", false},
		{`{"error":{"type":"configured"}}`, "configured", false},
	} {
		o := NewObserver("responses", false)
		o.SetStatus(400)
		o.Push([]byte(tc.body))
		f := o.Finish()
		if f.ModelError != tc.model || f.DisableCode() != tc.code {
			t.Errorf("%.80s: model=%v code=%q", tc.body, f.ModelError, f.DisableCode())
		}
	}
}

func TestUnpriceableCounters(t *testing.T) {
	conflict := fragmented("responses", false, `{"usage":{"input_tokens":4,"input_tokens_details":{"cached_tokens":3,"cache_write_tokens":2},"output_tokens":1}}`)
	if conflict.UsageState != "partial" || !conflict.UsageClamped || conflict.Usage == nil || conflict.Usage.CacheWriteTokens != 1 {
		t.Fatalf("overlapping cache counts: %+v", conflict)
	}
	for _, key := range []string{"cached_tokens", "cache_creation_tokens", "cache_write_tokens"} {
		f := fragmented("responses", false, `{"usage":{"input_tokens":4,"input_tokens_details":{"`+key+`":40},"output_tokens":1}}`)
		if f.Terminal != "completed" || f.UsageState != "partial" || !f.UsageClamped || f.Usage == nil || f.Usage.CachedInputTokens+f.Usage.CacheWriteTokens != 4 {
			t.Errorf("%s: %+v", key, f)
		}
	}
	f := fragmented("anthropic_messages", true, `data: {"message":{"usage":{"input_tokens":4}}}`+"\n\nevent: message_stop\n\n")
	if f.Terminal != "completed" || f.UsageState != "partial" || f.Usage == nil || f.Usage.InputTokens != 4 {
		t.Fatalf("missing output promoted: %+v", f)
	}
}

func TestProjectedNesting(t *testing.T) {
	const prefix = `{"usage":{"input_tokens":4,"output_tokens":1},"tools":`
	for _, depth := range []int{128, 10000} {
		body := prefix + strings.Repeat("[", depth-2) + `{"type":"string"}` + strings.Repeat("]", depth-2) + "}"
		f := fragmented("responses", false, body)
		if f.Malformed || f.Terminal != "completed" || f.UsageState != "final" {
			t.Errorf("depth %d: %+v", depth, f)
		}
		broken := fragmented("responses", false, strings.Replace(body, `"string"}`, `"string"]`, 1))
		if !broken.Malformed || broken.UsageState == "final" {
			t.Errorf("mismatched delimiter at depth %d: %+v", depth, broken)
		}
	}
}

func TestProjectedLongNumber(t *testing.T) {
	observe := func(number string) Facts {
		return fragmented("responses", false, `{"usage":{"input_tokens":1234,"output_tokens":1},"logprobs":[{"logprob":`+number+`}]}`)
	}
	zeros := strings.Repeat("0", 1020)
	valid := "-0.25" + zeros
	f := observe(valid + "e+" + zeros)
	if f.Malformed || f.Terminal != "completed" || f.UsageState != "final" || f.Usage == nil || f.Usage.InputTokens != 1234 {
		t.Fatal(f)
	}
	for _, invalid := range []string{"-00.25" + zeros, valid + "e+", valid + ".1"} {
		f := observe(invalid)
		if !f.Malformed || f.Terminal == "completed" || f.UsageState == "final" {
			t.Fatal(f)
		}
	}
}

func TestLongCounterStillChecksJSONSyntax(t *testing.T) {
	digits := strings.Repeat("9", 1025)
	for _, invalid := range []string{"0" + digits, digits + "e+", digits + "."} {
		f := fragmented("responses", false, `{"usage":{"input_tokens":`+invalid+`,"output_tokens":1}}`)
		if !f.Malformed || f.Terminal == "completed" {
			t.Fatal(f)
		}
	}
}
