package upstream

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestPrematureEOFAndExplicitFailure(t *testing.T) {
	for _, wire := range []string{`{"usage":{"input_tokens":1,"output_tokens":2},}`, `{"x":wat}`, `{"x":[1}}`, `{"x":"\q"}`, `{"x":`, `{}true`} {
		f := fragmented("responses", false, wire)
		if !f.MissingTerminal || f.Terminal != "" || f.Usage != nil {
			t.Errorf("%s: %+v", wire, f)
		}
	}
	f := fragmented("responses", false, `{"error":{"code":"insufficient_quota"},"usage":{"input_tokens":1,"output_tokens":2}}`)
	if f.Terminal != "failed" || f.FailureCode() != "insufficient_quota" || f.Usage == nil {
		t.Errorf("%+v", f)
	}
	f = fragmented("responses", true, "data: [DONE]\n\n")
	if !f.MissingTerminal || f.Terminal != "" {
		t.Errorf("%+v", f)
	}
}

func TestStickyTransformFailure(t *testing.T) {
	cause := errors.New("bad patch")
	p := NewPresentation(io.Discard, true)
	p.Transform = func([]byte) ([]byte, error) { return nil, cause }
	_, err := p.Write([]byte("data: {}\n\n"))
	if !errors.Is(err, ErrResponseTransform) || !errors.Is(err, cause) || p.Finish() != err {
		t.Fatalf("unclassified transform failure: %v", err)
	}
}

func TestRawEventsBeforeDelivery(t *testing.T) {
	o := NewObserver("responses", true)
	frames := []string{": heartbeat\r\n\r\n", "data: {\"type\":\"ping\"}\n\n", `data: {"type":"response.created"}` + "\n\n", `data: {"type":"response.output_text.delta","delta":"hello","usage":{"input_tokens":3,"output_tokens":1}}` + "\n\n", `data: {"type":"response.completed","response":{"usage":{"input_tokens":3,"output_tokens":2}}}` + "\n\n"}
	wire := []byte(strings.Join(frames, "") + "data: {\"type\":\"error\"}\n\n")
	for i, frame := range frames {
		n := o.PushEvent(wire)
		wire = wire[n:]
		f := o.Snapshot()
		if n != len(frame) || f.Events != i+1 || f.ProtocolEvent != (i >= 2) || f.Output != (i >= 3) || f.UsageState != []string{"missing", "missing", "missing", "partial", "final"}[i] {
			t.Fatalf("frame %d: consumed %d %+v", i, n, f)
		}
	}
	if o.PushEvent(wire) != 0 {
		t.Fatal("consumed beyond terminal")
	}
	f := o.Finish()
	if f.Terminal != "completed" || f.Usage == nil || f.Usage.OutputTokens != 2 {
		t.Fatalf("%+v", f)
	}
}

func TestChatEOF(t *testing.T) {
	o := NewObserver("chat_completion", true)
	o.Push([]byte(`data: {"choices":[{"delta":{"role":"assistant","content":""}}],"usage":null}` + "\n\n"))
	if f := o.Snapshot(); !f.ProtocolEvent || f.Output || f.UsageState != "missing" {
		t.Fatalf("%+v", f)
	}
	o.Push([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n"))
	if f := o.Snapshot(); !f.Output || f.Terminal != "" {
		t.Fatalf("%+v", f)
	}
	o.Push([]byte(`data: {"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":3}}` + "\n\n"))
	if f := o.Finish(); f.Terminal != "completed" || f.UsageState != "final" || f.Usage.OutputTokens != 3 {
		t.Fatalf("%+v", f)
	}
}

func TestChatInterruptedChoiceWaitsForSummary(t *testing.T) {
	o := NewObserver("chat_completion", true)
	o.SetChatRequest([]byte(`{"n":2}`))
	o.Push([]byte(`data: {"choices":[{"index":0,"finish_reason":"aborted"}]}` + "\n\n"))
	o.Push([]byte(`data: {"choices":[{"index":1,"finish_reason":"stop"}]}` + "\n\n"))
	if f := o.Snapshot(); !f.ChatFinished || f.Terminal != "" {
		t.Fatalf("premature terminal: %+v", f)
	}
	o.Push([]byte(`data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + "\n\n"))
	if f := o.Finish(); f.Terminal != "failed" || f.ErrorCode != "aborted" || f.UsageState != "final" || f.Usage.OutputTokens != 2 {
		t.Fatalf("EOF: %+v", f)
	}
}

func TestChatGeneratedOutput(t *testing.T) {
	for _, choice := range []string{
		`{"delta":{"reasoning_content":"thinking"}}`,
		`{"delta":{},"server_tool_event":{"type":"call_started","step":0,"call":{"type":"deepseek_web_search"}}}`,
	} {
		o := NewObserver("chat_completion", true)
		o.Push([]byte(`data: {"choices":[` + choice + "]}\n\n"))
		if !o.Snapshot().Output {
			t.Errorf("missed first output: %s", choice)
		}
	}
}

func TestUnconfirmedUsage(t *testing.T) {
	f := fragmented("responses", true, "data: "+`{"usage":{"input_tokens":1,"output_tokens":2}}`+"\n\ndata: {\"type\":\"response.completed\"}\n\n")
	if f.UsageState != "partial" || f.Usage == nil || f.Terminal != "completed" {
		t.Fatalf("%+v", f)
	}
	f = fragmented("responses", true, "event: response.completed\ndata: {bad}\n\ndata: {\"type\":\"response.completed\"}\n\n")
	if !f.Malformed || !f.MissingTerminal || f.Terminal != "" || f.UsageState != "invalid" {
		t.Fatalf("%+v", f)
	}
}

func TestJSONWaitsForEOF(t *testing.T) {
	o := NewObserver("responses", false)
	o.Push([]byte(`{"status":"completed","output":[{"text":"你好"},null,false,-1.2e-3],"usage":{"input_tokens":1,"output_tokens":2}}`))
	if f := o.Snapshot(); f.Terminal != "" || f.UsageState == "final" {
		t.Fatalf("%+v", f)
	}
	if f := o.Finish(); f.Terminal != "completed" || f.UsageState != "final" || f.Usage.OutputTokens != 2 {
		t.Fatalf("%+v", f)
	}
	f := fragmented("responses", false, `{"status":"failed","usage":{"input_tokens":1,"output_tokens":2}}`)
	if f.Terminal != "failed" || f.UsageState != "final" {
		t.Fatalf("%+v", f)
	}
}

func TestWSOutputAndInterrupt(t *testing.T) {
	o := NewObserver("responses-ws", true)
	f := o.WebSocket([]byte(`{"type":"response.function_call_arguments.delta","delta":"{}"}`))
	if !f.Output || !f.ProtocolEvent || f.Terminal != "" {
		t.Fatalf("%+v", f)
	}
	f = o.WebSocket([]byte(`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":3,"output_tokens":1}}}`))
	if f.Terminal != "interrupted" || f.UsageState != "final" || f.Events != 2 {
		t.Fatalf("%+v", f)
	}
	if got := o.WebSocket([]byte(`{"type":"error"}`)); got.Terminal != "interrupted" || got.Events != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestTransformLimitAndFinish(t *testing.T) {
	p := NewPresentation(io.Discard, true)
	p.Transform = func([]byte) ([]byte, error) { return nil, errors.New("bad event") }
	_, err := p.Write(make([]byte, maxFrame+1))
	if !errors.Is(err, ErrResponseTransform) || err != p.Finish() {
		t.Fatalf("limit: %v", err)
	}
	p = NewPresentation(io.Discard, true)
	p.Transform = func([]byte) ([]byte, error) { return nil, io.ErrUnexpectedEOF }
	_, err = p.Write([]byte("data: {}"))
	if err != nil || !errors.Is(p.Finish(), ErrResponseTransform) || !errors.Is(p.Finish(), io.ErrUnexpectedEOF) {
		t.Fatalf("finish: %v / %v", err, p.Finish())
	}
}

func TestChatWebToolsIgnoreN(t *testing.T) {
	for _, tc := range []struct{ tools, terminal string }{
		{`[{"type":"deepseek_web_search"}]`, "completed"},
		{`[{"type":"function","function":{"name":"other"}},{"type":"deepseek_read_url"}]`, "completed"},
		{`[{"type":"function","function":{"name":"deepseek_web_search"}}]`, "incomplete"},
	} {
		o := NewObserver("chat_completion", true)
		o.SetChatRequest([]byte(`{"n":2,"tools":` + tc.tools + `}`))
		o.Push([]byte(`data: {"choices":[{"index":0,"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
		if f := o.Finish(); f.Terminal != tc.terminal {
			t.Errorf("tools=%s: %+v", tc.tools, f)
		}
	}
}

func TestChatCompletionAcrossChoices(t *testing.T) {
	const start = `data: {"choices":[{"index":0},{"index":1}]}` + "\n\n"
	const first = `data: {"choices":[{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + "\n\n"
	const last = `data: {"choices":[{"index":1,"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":5}}` + "\n\n"
	observe := func(wire string) Facts {
		o := NewObserver("chat", true)
		o.SetChatRequest([]byte(`{"n":2}`))
		for _, b := range []byte(wire) {
			o.Push([]byte{b})
		}
		return o.Finish()
	}
	f := observe(start + first)
	if !f.MissingTerminal || f.Terminal != "" || f.UsageState != "partial" || f.Usage == nil || f.Usage.OutputTokens != 2 {
		t.Fatalf("unfinished: %+v", f)
	}
	f = observe(start + first + last)
	if f.Terminal != "completed" || f.UsageState != "final" || f.Usage.OutputTokens != 5 {
		t.Fatalf("finished: %+v", f)
	}
	f = observe(start + first + last + "data: {\"choices\":[],\"usage\":null}\n\ndata: [DONE]\n\n")
	if f.Terminal != "completed" || f.UsageState != "invalid" || f.Usage != nil || !f.UsageInvalid {
		t.Fatalf("null summary: %+v", f)
	}
}

func TestNonterminalJSON(t *testing.T) {
	want := Usage{InputTokens: 3, OutputTokens: 1}
	for _, tc := range []struct{ op, wire string }{
		{"responses", `{"type":"response.output_text.delta","delta":"a","usage":{"input_tokens":3,"output_tokens":1}}`},
		{"responses", `{"response":{"status":"in_progress","usage":{"input_tokens":3,"output_tokens":1}}}`},
		{"chat", `{"object":"chat.completion.chunk","choices":[{"delta":{"content":"a"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`},
	} {
		f := fragmented(tc.op, false, tc.wire)
		if !f.MissingTerminal || f.Terminal != "" || f.UsageState != "partial" || f.Usage == nil || *f.Usage != want {
			t.Errorf("%s: %+v usage=%+v", tc.wire, f, f.Usage)
		}
	}
}

func TestIgnoredControlAndGeneration(t *testing.T) {
	o := NewObserver("responses-ws", true)
	f := o.WebSocket([]byte(`{"type":"response.output_text.delta","delta":"x","usage":{"input_tokens":3,"output_tokens":1}}`))
	if !f.Output || f.UsageState != "partial" || f.Usage.OutputTokens != 1 {
		t.Errorf("delta: %+v", f)
	}
	f = o.WebSocket([]byte(`{"type":"response.interrupt.failed","error":{"code":"too_late"},"usage":{"input_tokens":9,"output_tokens":9}}`))
	if f.Terminal != "" || f.ErrorCode != "" || f.UsageState != "partial" || f.Usage.OutputTokens != 1 {
		t.Errorf("ack: %+v", f)
	}
	f = o.WebSocket([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":3,"output_tokens":2}}}`))
	if f.Terminal != "completed" || f.UsageState != "final" || f.Usage.OutputTokens != 2 {
		t.Errorf("completion: %+v", f)
	}
}

func TestChatChoiceIndices(t *testing.T) {
	const first = `data: {"choices":[{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1}}` + "\n\n"
	const second = `data: {"choices":[{"index":1,"finish_reason":"stop"}]}` + "\n\n"
	const done = "data: [DONE]\n\n"
	for _, extra := range []string{first, `data: {"choices":[{"index":2,"finish_reason":"stop"}]}` + "\n\n", `data: {"choices":[{"finish_reason":"stop"}]}` + "\n\n"} {
		o := NewObserver("chat", true)
		o.SetChatRequest([]byte(`{"n":2}`))
		o.Push([]byte(first + extra + second + done))
		if f := o.Finish(); f.Terminal != "incomplete" || f.ChatFinished || f.UsageState != "partial" {
			t.Errorf("%s: %+v", extra, f)
		}
	}
	o := NewObserver("chat", true)
	o.SetChatRequest([]byte(`{"n":2}`))
	o.Push([]byte(first + second + done))
	if f := o.Finish(); f.Terminal != "completed" || f.UsageState != "partial" || f.Usage == nil || f.Usage.OutputTokens != 1 {
		t.Fatalf("early usage: %+v", f)
	}
}

func TestChatLargeJSONChoices(t *testing.T) {
	o := NewObserver("chat", false)
	o.SetChatRequest([]byte(`{"n":2}`))
	o.Push([]byte(`{"choices":[{"message":{"content":"` + strings.Repeat("x", 32000) + `"},"index":1,"finish_reason":"stop"},{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1}}`))
	if f := o.Finish(); f.Terminal != "completed" || f.UsageState != "final" {
		t.Fatalf("%+v", f)
	}
}

func TestChatSummaryStartsTailWithoutCompleting(t *testing.T) {
	o := NewObserver("chat_completion", true)
	for _, usage := range []string{`null`, `{}`, `"bad"`, `{"prompt_tokens":"bad"}`, `{"prompt_tokens":4}`} {
		o.Push([]byte(`data: {"choices":[],"usage":` + usage + "}\n\n"))
		if f := o.Snapshot(); f.ChatSummary || f.ChatFinished || f.Terminal != "" {
			t.Fatal(usage, f)
		}
	}
	o.Push([]byte(`data: {"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1}}` + "\n\n"))
	if f := o.Snapshot(); !f.ChatSummary || f.ChatFinished || f.Terminal != "" {
		t.Fatal(f)
	}
	o.Push([]byte(`data: {"error":{"code":"bad","message":"failed"}}` + "\n\n"))
	if f := o.Finish(); f.Terminal != "failed" || f.ErrorCode != "bad" {
		t.Fatal(f)
	}
}
